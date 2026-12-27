package fastschema

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
)

const (
	readyTimeout     = 2 * time.Second
	readyReuse       = time.Second // how long a result is used again
	readyReportEvery = time.Minute
)

var errReadyTimeout = errors.New("the check of the database did not end in time")

// readiness checks the database for all probes together. Anyone can send probes, so
// they must not use more than one connection.
type readiness struct {
	ping   func(ctx context.Context) error
	report func(err error) // gets nil when the database works again

	mu         sync.Mutex
	last       *readyCheck
	reportedAt time.Time // zero if the last check succeeded
}

type readyCheck struct {
	started time.Time
	done    chan struct{} // closed when the fields below are set
	ended   time.Time
	ok      bool
}

func (r *readiness) check() bool {
	check := r.current()

	// A client that ignores its context must not block the probes. Others end a moment
	// after the timeout, and know more about the reason.
	timeout := time.NewTimer(time.Until(check.started.Add(readyTimeout + 100*time.Millisecond)))
	defer timeout.Stop()

	select {
	case <-check.done:
		return check.ok
	case <-timeout.C:
	}

	// Both can be true if the check has ended late.
	select {
	case <-check.done:
		return check.ok
	default:
		r.reportResult(errReadyTimeout)
		return false
	}
}

// current returns the running check or the last one, or starts a new one if that is
// too old.
func (r *readiness) current() *readyCheck {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.last != nil {
		select {
		case <-r.last.done:
			if time.Since(r.last.ended) < readyReuse {
				return r.last
			}
		default:
			return r.last
		}
	}

	r.last = &readyCheck{started: time.Now(), done: make(chan struct{})}
	go r.run(r.last)

	return r.last
}

func (r *readiness) run(check *readyCheck) {
	// The check belongs to all probes that wait for it, not to a single request.
	ctx, cancel := context.WithTimeout(context.Background(), readyTimeout)
	defer cancel()

	err := r.ping(ctx)
	r.reportResult(err)
	check.ok, check.ended = err == nil, time.Now()
	close(check.done)
}

// reportResult reports changes, and repeats a failure from time to time.
func (r *readiness) reportResult(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if err == nil {
		if !r.reportedAt.IsZero() {
			r.reportedAt = time.Time{}
			r.report(nil)
		}
		return
	}

	if r.reportedAt.IsZero() || time.Since(r.reportedAt) >= readyReportEvery {
		r.reportedAt = time.Now()
		r.report(err)
	}
}

// isReady reports whether the app can serve requests.
func (a *App) isReady() bool {
	return !a.stopping.Load() && a.readiness.check() && !a.stopping.Load()
}

func (a *App) reportReadiness(err error) {
	if a.stopping.Load() {
		return // The database is closed on purpose.
	}

	if err != nil {
		a.Logger().Errorf("the app is not ready, the database does not answer: %v", err)
		return
	}
	a.Logger().Info("The app is ready again, the database answers")
}

func (a *App) pingDB(ctx context.Context) (err error) {
	// It runs in its own goroutine, where a panic of a custom client would end the app.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()

	client := a.DB()
	if err = pingClient(ctx, client); err == nil {
		return nil
	}

	// A reload can replace the client in the meantime, and close the old one.
	if current := a.DB(); current != client {
		return pingClient(ctx, current)
	}

	return err
}

func pingClient(ctx context.Context, client db.Client) error {
	sqlDB := client.DB()
	if sqlDB == nil {
		_, err := client.Query(ctx, "SELECT 1")
		return err
	}

	// The driver of SQLite has no ping, and a query without a table does not read the
	// file.
	if client.Dialect() == dialect.SQLite {
		_, err := sqlDB.ExecContext(ctx, "SELECT 1 FROM sqlite_master LIMIT 1")
		return err
	}

	return sqlDB.PingContext(ctx)
}
