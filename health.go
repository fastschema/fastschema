package fastschema

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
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
	client func() db.Client // the current client of the app
	report func(err error)  // gets nil when the database works again

	mu         sync.Mutex
	checks     map[any]*readyCheck // the running or last check by clientKey
	reportedAt time.Time           // time of the last reported failure
	failing    bool                // a failure was reported, and no success after it
}

type readyCheck struct {
	key     any // of the client
	started time.Time
	done    chan struct{} // closed when the fields below are set
	ended   time.Time
	ok      bool
}

func (c *readyCheck) isDone() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

// clientKey identifies a client. Custom clients can have a type that can not be
// compared, then all clients of this type count as one.
func clientKey(client db.Client) any {
	if !reflect.ValueOf(client).Comparable() {
		return reflect.TypeOf(client)
	}

	return client
}

func (r *readiness) check() bool {
	for {
		client := r.client()
		if r.wait(r.current(client)) {
			return true
		}

		// A reload can replace the client in the meantime, and close the old one.
		if clientKey(r.client()) == clientKey(client) {
			return false
		}
	}
}

// wait returns the result of the check.
func (r *readiness) wait(check *readyCheck) bool {
	// A client that ignores its context must not block the probes. Others end a moment
	// after the timeout, and know more about the reason.
	timeout := time.NewTimer(time.Until(check.started.Add(readyTimeout + 100*time.Millisecond)))
	defer timeout.Stop()

	select {
	case <-check.done:
	case <-timeout.C:
		// Both can be true if the check has ended late.
		if !check.isDone() {
			r.reportResult(check, errReadyTimeout)
			return false
		}
	}

	return check.ok
}

// current returns the running check of the client or its last one, or starts a new one
// if that is too old. A check that hangs does not affect the client after a reload.
func (r *readiness) current(client db.Client) *readyCheck {
	r.mu.Lock()
	defer r.mu.Unlock()

	key := clientKey(client)
	if check := r.checks[key]; check != nil && (!check.isDone() || time.Since(check.ended) < readyReuse) {
		return check
	}

	// Clients that were replaced are only kept while their check runs.
	maps.DeleteFunc(r.checks, func(_ any, check *readyCheck) bool { return check.isDone() })
	if r.checks == nil {
		r.checks = map[any]*readyCheck{}
	}

	check := &readyCheck{key: key, started: time.Now(), done: make(chan struct{})}
	r.checks[key] = check
	go r.run(check, client)

	return check
}

func (r *readiness) run(check *readyCheck, client db.Client) {
	// The check belongs to all probes that wait for it, not to a single request.
	ctx, cancel := context.WithTimeout(context.Background(), readyTimeout)
	defer cancel()

	err := pingClient(ctx, client)
	r.reportResult(check, err)
	check.ok, check.ended = err == nil, time.Now()
	close(check.done)
}

// reportResult reports failures at most once per readyReportEvery, and the first success
// after a reported failure. So an unstable database does not fill the log.
func (r *readiness) reportResult(check *readyCheck, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if check.key != clientKey(r.client()) {
		return // The client was replaced.
	}

	if err == nil {
		if r.failing {
			r.failing = false
			r.report(nil)
		}
		return
	}

	if r.reportedAt.IsZero() || time.Since(r.reportedAt) >= readyReportEvery {
		r.reportedAt, r.failing = time.Now(), true
		r.report(err)
	}
}

// isReady reports whether the app can serve requests.
func (a *App) isReady() bool {
	// The shutdown can begin while the check runs.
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

func pingClient(ctx context.Context, client db.Client) (err error) {
	// It runs in its own goroutine, where a panic of a custom client would end the app.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()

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
