package jobservice

import (
	"context"
	"errors"
	"time"
)

const (
	// maxSleep is how often a schedule looks at the clock, which can be changed, or go on
	// while the computer sleeps.
	maxSleep = 30 * time.Second
	// maxDelay is how late a scheduled time begins at most, if it does not wait for a
	// place. It is not made up after that.
	maxDelay = time.Minute
	// dueRetry is the time until another try after an error of the database.
	dueRetry = 5 * time.Second
	// maxDecisions is how often the state can change between a query and its statement.
	maxDecisions = 10
)

// follow waits for the scheduled times of a job after the given one.
func (s *JobService) follow(ctx context.Context, j *job, after time.Time) {
	clock := s.options.Clock
	for {
		at := j.Next(after)
		if at.IsZero() {
			// The next February 29 on a certain day of the week can be too far away.
			s.warnf(j, "it does not run anymore, because its schedule has no time in the next years")
			return
		}
		if !s.sleepUntil(ctx, at) {
			return
		}

		after = at
		if now := clock.Now(); now.Sub(at) > maxDelay {
			s.warnf(j, "the scheduled time %s has passed while the app did not run", format(at))
			after = now
			continue
		}

		s.due(ctx, j, at, j.Next(at))
	}
}

// sleepUntil returns false if the context ends.
func (s *JobService) sleepUntil(ctx context.Context, until time.Time) bool {
	for {
		left := until.Sub(s.options.Clock.Now())
		if left <= 0 {
			return ctx.Err() == nil
		}

		select {
		case <-ctx.Done():
			return false
		case <-s.options.Clock.After(min(left, maxSleep)):
		}
	}
}

// due begins the run for a scheduled time, or decides that there is none. It returns
// before the next scheduled time.
func (s *JobService) due(ctx context.Context, j *job, at, next time.Time) {
	hasPlace := s.tryPlace()
	defer func() {
		if hasPlace {
			<-s.places
		}
	}()

	for {
		r, decided, err := s.decide(ctx, j, at, hasPlace)
		missingTable := s.reportError(ctx, j, err)
		switch {
		case r != nil:
			// The run gives the place back. Stop waits for this function before it waits
			// for the runs.
			hasPlace = false
			s.runs.Go(func() { s.run(r) })
			return
		case decided || missingTable:
			return
		case err != nil:
			retryAt := s.options.Clock.Now().Add(dueRetry)
			if retryAt.Sub(at) > maxDelay || !next.IsZero() && retryAt.After(next) {
				s.warnf(j, "the scheduled time %s is skipped, because the state of the job cannot be read or changed", format(at))
				return
			}
			if !s.sleepUntil(ctx, retryAt) {
				return
			}
		case !hasPlace:
			if hasPlace = s.waitForPlace(ctx, next); hasPlace {
				continue
			}
			if ctx.Err() != nil {
				return
			}
			// Another instance can have run it meanwhile.
			if _, decided, err := s.decide(ctx, j, at, false); !decided && err == nil {
				s.warnf(j, "the scheduled time %s is skipped, because %d other jobs ran until the next one", format(at), s.options.MaxJobs)
			}
			return
		}
	}
}

func (s *JobService) tryPlace() bool {
	select {
	case s.places <- struct{}{}:
		return true
	default:
		return false
	}
}

// waitForPlace returns false if there is no place until the given time, or if the
// context ends.
func (s *JobService) waitForPlace(ctx context.Context, until time.Time) bool {
	for {
		sleep := maxSleep
		if !until.IsZero() {
			sleep = min(sleep, until.Sub(s.options.Clock.Now()))
		}
		if sleep <= 0 {
			return false
		}

		select {
		case <-ctx.Done():
			return false
		case s.places <- struct{}{}:
			return true
		case <-s.options.Clock.After(sleep):
		}
	}
}

// decide claims the job for a scheduled time if there is a place for it, or skips the
// time if the job still runs. The time is also decided if another instance was faster.
func (s *JobService) decide(ctx context.Context, j *job, at time.Time, hasPlace bool) (_ *run, decided bool, err error) {
	store := s.store()
	for range maxDecisions {
		row, err := store.row(ctx, j)
		if err != nil {
			return nil, false, err
		}

		now := s.options.Clock.Now()
		switch {
		case isDecided(row, at, now):
			return nil, true, nil
		case isLeased(row, now):
			skipped, err := store.skip(ctx, j, at, now)
			if skipped {
				s.warnf(j, "the scheduled time %s is skipped, because the last run still goes on", format(at))
			}
			if skipped || err != nil {
				return nil, skipped, err
			}
		case !hasPlace:
			return nil, false, nil
		default:
			r := newRun(j, at, now, row)
			claimed, err := store.claim(ctx, r, row, stateRunning, now)
			if err != nil {
				return nil, false, err
			}
			if claimed {
				s.warnAboutInterruption(j, row)
				return r, true, nil
			}
		}
		// The row has changed since it was read.
	}

	return nil, false, errors.New("the state changes all the time")
}

func format(t time.Time) string { return t.Format(time.RFC3339) }
