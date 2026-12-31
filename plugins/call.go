package plugins

import (
	"context"
	"errors"
	"sync"
	"time"
)

// maxParallelFetches is how many requests of one call run at the same time. The
// others wait, because all responses are kept in memory.
const maxParallelFetches = 10

var (
	errCallEnded    = errors.New("the time limit of the function ended")
	errNoCall       = errors.New("fetch can only be used in Init, hooks and resources")
	errTooManyCalls = errors.New("too many plugin calls use fetch or $mailer at the same time, see APP_PLUGIN_MAX_EXTERNAL_CALLS")
)

// call is one call of a plugin function. Requests run in other goroutines, but never
// longer than the call, because the next call uses the same runtime.
type call struct {
	ctx    context.Context
	cancel context.CancelFunc
	slots  chan struct{}
	parent context.Context // of the request, or nil
	// places is shared by all plugins of the app. A call that uses something outside of
	// the app has one until its end.
	places chan struct{}

	mu      sync.Mutex
	placed  bool
	ended   bool
	watched bool
	running sync.WaitGroup
	fetches map[int64]context.CancelFunc
}

// newCall starts a call. The first context of the arguments cancels it.
func newCall(places chan struct{}, timeout time.Duration, args ...any) *call {
	// The context of a request must not be used after the request, but a connection can
	// keep the context that it was made for. So the parent is not the real parent.
	ctx, cancel := context.WithCancel(context.Background())
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(context.Background(), timeout)
	}

	return &call{
		ctx:     ctx,
		cancel:  cancel,
		places:  places,
		slots:   make(chan struct{}, maxParallelFetches),
		fetches: map[int64]context.CancelFunc{},
		parent:  firstContext(args),
	}
}

func firstContext(args []any) context.Context {
	for _, arg := range args {
		if ctx, ok := arg.(context.Context); ok && ctx != nil {
			return ctx
		}
	}

	return nil
}

// watch cancels the call when its parent is done. Only calls that wait for something
// outside of the app need it.
func (c *call) watch() {
	if c.watched || c.parent == nil {
		return
	}

	c.watched = true
	// The channel is read now, because the parent must not be used after the call.
	done := c.parent.Done()
	go func() {
		select {
		case <-done:
			c.cancel()
		case <-c.ctx.Done():
		}
	}()
}

// takePlace never waits. A call that waits would hold its runtime as well, and it could
// wait for the call whose hook it is.
func (c *call) takePlace() error {
	if c.placed {
		return nil
	}

	select {
	case c.places <- struct{}{}:
		c.placed = true
		return nil
	default:
		return errTooManyCalls
	}
}

// start runs the function in another goroutine, which the end of the call cancels and
// waits for. It belongs to the call until finish.
func (c *call) start(id int64, run func(ctx context.Context)) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.ended {
		return errNoCall
	}
	if err := c.takePlace(); err != nil {
		return err
	}

	c.watch()
	ctx, cancel := context.WithCancel(c.ctx)
	c.fetches[id] = cancel
	c.running.Go(func() {
		defer cancel()
		run(ctx)
	})

	return nil
}

// stop cancels a function that start runs.
func (c *call) stop(id int64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if cancel := c.fetches[id]; cancel != nil {
		cancel()
	}
}

// finish must be called by the code that waits for the promise. If this code has not
// run at the end of the call, it would run in the next one.
func (c *call) finish(id int64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	delete(c.fetches, id)
}

// wait runs a function that has no context. It returns when the call is canceled, and
// the function goes on without it.
func (c *call) wait(run func() error) error {
	c.mu.Lock()
	if c.ctx.Err() != nil {
		c.mu.Unlock()
		return errCallEnded
	}
	err := c.takePlace()
	c.watch()
	c.mu.Unlock()
	if err != nil {
		return err
	}

	result := make(chan error, 1)
	go func() { result <- run() }()

	select {
	case err := <-result:
		return err
	case <-c.ctx.Done():
		// Not the error of the context, which can also be one of the function.
		return errCallEnded
	}
}

// end stops everything that still runs. It returns whether something was not finished.
func (c *call) end() bool {
	c.mu.Lock()
	unfinished := len(c.fetches) > 0
	c.ended = true
	c.mu.Unlock()

	c.cancel()
	c.running.Wait()
	if c.placed {
		<-c.places
	}

	return unfinished
}
