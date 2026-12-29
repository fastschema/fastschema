// Package jobservice runs the jobs of plugins on their schedules. The state of a job is
// in the database, so that several instances of the app run each scheduled time once.
package jobservice

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/google/uuid"
)

type AppLike interface {
	DB() db.Client
	Logger() logger.Logger
}

// Job is a function with a schedule. Run returns soon after its context has ended.
type Job interface {
	Plugin() string
	Name() string
	Schedule() string
	Timezone() string
	Timeout() time.Duration
	Next(after time.Time) time.Time
	Run(ctx context.Context, scheduledAt, lastSuccessAt time.Time) error
}

// Clock is the time of an instance.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type systemClock struct{}

func (systemClock) Now() time.Time                         { return time.Now() }
func (systemClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Options are the settings of one instance.
type Options struct {
	Disabled bool // the jobs are only listed
	MaxJobs  int  // that run at the same time, 0 for the default
	Clock    Clock
}

var errShutdown = errors.New("canceled, because the app was shut down")

// stopLimit is for the runs that a shutdown cancels: they have to end and to store that.
// It is the longest time that Stop needs after the end of its context.
const stopLimit = 3 * time.Second

type JobService struct {
	app     AppLike
	jobs    []*job
	options Options
	places  chan struct{}

	mu       sync.Mutex // protects started and stopping
	started  bool
	stopping bool

	stop       context.CancelFunc      // of the schedules
	abort      context.CancelCauseFunc // of the runs
	endQueries context.CancelFunc      // of all statements
	stopCtx    context.Context
	abortCtx   context.Context
	queryCtx   context.Context
	loops      sync.WaitGroup
	runs       sync.WaitGroup

	reports reports
}

type job struct {
	Job

	id uuid.UUID
}

func New(app AppLike) *JobService {
	s := &JobService{app: app}
	s.stopCtx, s.stop = context.WithCancel(context.Background())
	s.abortCtx, s.abort = context.WithCancelCause(context.Background())
	s.queryCtx, s.endQueries = context.WithCancel(context.Background())

	return s
}

// Configure sets the jobs. It must be called before Start.
func (s *JobService) Configure(jobs []Job, options Options) {
	if options.MaxJobs <= 0 {
		options.MaxJobs = fs.DefaultPluginMaxJobs
	}
	if options.Clock == nil {
		options.Clock = systemClock{}
	}

	s.options, s.places = options, make(chan struct{}, options.MaxJobs)
	for _, j := range jobs {
		s.jobs = append(s.jobs, &job{Job: j, id: jobID(j.Plugin(), j.Name())})
	}
}

// HasJobs returns whether a plugin has a job, also if this instance runs none.
func (s *JobService) HasJobs() bool { return len(s.jobs) > 0 }

// Start runs the jobs on their schedules until Stop is called. It does nothing if there
// are no jobs or if this instance runs none.
func (s *JobService) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.stopping || s.options.Disabled || !s.HasJobs() {
		return
	}

	s.started = true
	// The app does not wait for an answer of the database here.
	s.loops.Go(func() { s.checkTable(s.stopCtx) })
	now := s.options.Clock.Now()
	for _, j := range s.jobs {
		s.loops.Go(func() { s.follow(s.stopCtx, j, now) })
	}
}

// StopScheduling begins no more runs. It does not wait for the statement of a schedule
// that is on its way, because the database may not answer. If it still claims a job, Stop
// waits for the run.
func (s *JobService) StopScheduling() { s.stopScheduling() }

func (s *JobService) stopScheduling() (started bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopping = true
	s.stop()

	return s.started
}

// Stop waits for the runs until the context ends, and cancels the other ones. It returns
// at most stopLimit after that, also if the database does not answer.
func (s *JobService) Stop(ctx context.Context) {
	if !s.stopScheduling() {
		return
	}

	finished := make(chan struct{})
	go func() {
		s.loops.Wait() // They can begin a run.
		s.runs.Wait()
		close(finished)
	}()

	select {
	case <-finished:
	case <-ctx.Done():
	}

	s.abort(errShutdown)
	select {
	case <-finished:
	case <-time.After(stopLimit):
	}
	s.endQueries()
}
