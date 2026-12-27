package jobservice

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/fs"
	"github.com/google/uuid"
)

var (
	errLeaseLost    = errors.New("canceled, because another instance of the app has the job now")
	errLeaseUnknown = errors.New("canceled, because the database could not be reached for too long")
)

// run is a job that this instance has claimed.
type run struct {
	job           *job
	lease         string
	manual        bool
	waiting       bool // for a place
	scheduledAt   time.Time
	startedAt     time.Time
	lastSuccessAt time.Time
}

// newRun returns the run that follows the one in the row.
func newRun(j *job, at, now time.Time, row *fs.PluginJob) *run {
	r := &run{job: j, lease: uuid.NewString(), scheduledAt: at, startedAt: now}
	if row.LastSuccessAt > 0 {
		r.lastSuccessAt = time.UnixMilli(row.LastSuccessAt).UTC()
	}

	return r
}

// run runs a job that is claimed, stores the result and gives the place back.
func (s *JobService) run(r *run) {
	ctx, cancel := context.WithCancelCause(s.abortCtx)
	var renewals sync.WaitGroup
	renewals.Go(func() { s.keepLease(ctx, cancel, r) })

	err := s.takePlace(ctx, r)
	if err == nil {
		err = s.call(ctx, r)
		<-s.places
	}

	cancel(nil)
	renewals.Wait()
	s.finish(r, err)
}

// takePlace waits for a place if the run has none.
func (s *JobService) takePlace(ctx context.Context, r *run) error {
	if !r.waiting {
		return nil
	}

	select {
	case <-s.stopCtx.Done():
		return errShutdown
	case <-ctx.Done():
		return context.Cause(ctx)
	case s.places <- struct{}{}:
	}

	r.startedAt = s.options.Clock.Now()
	if _, err := s.store().leased(ctx, r, func(update *sql.UpdateBuilder) {
		update.Set("state", stateRunning).Set("started_at", r.startedAt.UnixMilli())
	}); err != nil {
		// Only the list shows the wrong state.
		s.reportError(ctx, r.job, err)
	}

	return nil
}

func (s *JobService) call(ctx context.Context, r *run) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()

	return r.job.Run(ctx, r.scheduledAt, r.lastSuccessAt)
}

// keepLease renews the lease until the context ends. It cancels the run before another
// instance can begin one.
func (s *JobService) keepLease(ctx context.Context, cancel context.CancelCauseFunc, r *run) {
	clock := s.options.Clock
	renewed, wait := clock.Now(), leaseInterval
	for {
		select {
		case <-ctx.Done():
			return
		case <-clock.After(wait):
		}

		store, now := s.store(), clock.Now()
		ok, err := store.renew(ctx, r, now)
		switch {
		case err == nil && ok:
			renewed, wait = now, leaseInterval
		case err == nil:
			cancel(errLeaseLost)
			return
		case !store.hasOneWriter() && clock.Now().Sub(renewed) > leaseLimit:
			// On SQLite, the run itself can be the reason, with a long transaction. Other
			// instances cannot claim the job during that either.
			cancel(errLeaseUnknown)
			return
		default:
			wait = leaseRetry
		}
	}
}

// finish logs and stores the result of a run, and releases the lease.
func (s *JobService) finish(r *run, err error) {
	now := s.options.Clock.Now()
	if err != nil {
		s.app.Logger().Errorf("plugin %s: job %s: %v", r.job.Plugin(), r.job.Name(), err)
	}

	set := func(update *sql.UpdateBuilder) {
		update.Set("finished_at", now.UnixMilli()).
			Set("duration_ms", max(now.Sub(r.startedAt).Milliseconds(), 0)).
			Set("error", storedError(err)).
			Set("lease", "").
			Set("lease_until", 0)
		if err != nil {
			update.Set("state", stateFailed)
		} else {
			update.Set("state", stateSuccess).Set("last_success_at", r.startedAt.UnixMilli())
		}
	}

	// Without the change, the job can only run again when the lease has ended.
	var storeErr error
	for try := range 3 {
		if try > 0 {
			if s.abortCtx.Err() != nil {
				break // The shutdown does not wait longer.
			}
			select {
			case <-s.abortCtx.Done(): // This is the last try.
			case <-time.After(time.Duration(try) * time.Second):
			}
		}
		var ok bool
		if ok, storeErr = s.store().leased(context.Background(), r, set); storeErr == nil {
			if !ok {
				s.warnf(r.job, "the result of the run is not stored, because another instance has the job now")
			}
			return
		}
	}
	s.app.Logger().Errorf("plugin %s: job %s: the result of the run cannot be stored: %v", r.job.Plugin(), r.job.Name(), storeErr)
}
