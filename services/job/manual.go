package jobservice

import (
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
)

// startNow claims a job and runs it in the background. The run waits if there is no
// place for it, but it has the job from now on.
func (s *JobService) startNow(c fs.Context, j *job) (*fs.PluginJob, error) {
	if !s.reserve() {
		return nil, errors.ServiceUnavailable("The jobs do not run, because the app starts or shuts down")
	}

	hasPlace := s.tryPlace()
	r, err := s.claimNow(c, j, !hasPlace)
	if err != nil {
		if hasPlace {
			<-s.places
		}
		s.runs.Done()
		return nil, err
	}

	begin := r.row()
	go func() {
		defer s.runs.Done()
		s.run(r)
	}()

	return begin, nil
}

// reserve makes a shutdown wait for a run that begins outside of the schedules. The
// caller has to call runs.Done.
func (s *JobService) reserve() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.stopping {
		return false
	}

	s.runs.Add(1)
	return true
}

func (s *JobService) claimNow(c fs.Context, j *job, waiting bool) (*run, error) {
	store := s.store()
	for range maxDecisions {
		row, err := store.row(c, j)
		if err != nil {
			return nil, s.failed(c, err)
		}

		now := s.options.Clock.Now()
		if isLeased(row, now) {
			break
		}

		r := newRun(j, now, now, row)
		r.manual, r.waiting = true, waiting
		claimed, err := store.claim(c, r, row, utils.If(waiting, stateWaiting, stateRunning), now)
		if err != nil {
			return nil, s.failed(c, err)
		}
		if claimed {
			s.warnAboutInterruption(j, row)
			return r, nil
		}
		// Another run has begun since the row was read, and can have ended, too.
	}

	return nil, conflict("The job runs already")
}

// row describes the begin of a run.
func (r *run) row() *fs.PluginJob {
	row := &fs.PluginJob{
		State:       utils.If(r.waiting, stateWaiting, stateRunning),
		ScheduledAt: r.scheduledAt.UnixMilli(), StartedAt: r.startedAt.UnixMilli(),
		LeaseUntil: r.startedAt.Add(leaseTime).UnixMilli(),
	}
	if !r.lastSuccessAt.IsZero() {
		row.LastSuccessAt = r.lastSuccessAt.UnixMilli()
	}

	return row
}
