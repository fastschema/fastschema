package plugins

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/qjs"
)

const (
	// jobStartLimit is for the runtime and the code of the plugin outside of functions.
	jobStartLimit = time.Minute
	// jobStopLimit is how long a run can go on after its end.
	jobStopLimit = time.Second
	// jobLoopMargin is the time after the limit when a loop without await is stopped, so
	// that everything else is canceled first.
	jobLoopMargin = 100 * time.Millisecond
)

// jobScript calls the function of a job. All of it runs while Go waits for the promise,
// so the function has one time limit. The promise of canceled is resolved when the run
// has to end, because the function can wait for something that never happens.
const jobScript = `(functions, name, context, job, canceled) => Promise.race([
	(async () => {
		await null;
		await functions[name](context, job);
	})(),
	canceled().then(() => { throw new Error('canceled'); }),
])`

// jobContext is the context of a run. A getter or a hook that asks for the user gets
// none.
type jobContext struct{ ctx context.Context }

func (c *jobContext) Deadline() (time.Time, bool) { return c.ctx.Deadline() }
func (c *jobContext) Done() <-chan struct{}       { return c.ctx.Done() }
func (c *jobContext) Err() error                  { return c.ctx.Err() }
func (c *jobContext) Value(key any) any           { return c.ctx.Value(key) }
func (c *jobContext) User() *fs.User              { return nil }

// Run calls the function of the job in its own runtime and waits for its end. When the
// time limit or the context ends, it returns soon with the cause.
//
// Only the time limit can stop a loop that never waits, see qjs.Option. If the context
// ends before that, Run does not wait for the loop. The loop has no access to the
// database or to other servers anymore, because its context has ended.
func (j *Job) Run(ctx context.Context, scheduledAt, lastSuccessAt time.Time) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	errLimit := fmt.Errorf("the time limit of %.0f seconds ended", j.timeout.Seconds())
	limit := time.AfterFunc(jobStartLimit, func() { cancel(errLimit) })
	defer limit.Stop()

	result := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				result <- fmt.Errorf("panic: %v\n%s", r, debug.Stack())
			}
		}()
		result <- j.run(ctx, limit, scheduledAt, lastSuccessAt)
	}()

	select {
	case err := <-result:
		if err == nil || ctx.Err() == nil {
			return err
		}
	case <-ctx.Done():
		select {
		case err := <-result:
			if err == nil {
				return nil
			}
		case <-time.After(jobStopLimit):
		}
	}

	return context.Cause(ctx)
}

func (j *Job) run(ctx context.Context, limit *time.Timer, scheduledAt, lastSuccessAt time.Time) error {
	jobCtx := &jobContext{ctx}
	rt, err := j.plugin.newRuntime(j.timeout+jobLoopMargin, jobCtx)
	if err != nil {
		return err
	}
	defer rt.Close()

	limit.Reset(j.timeout)
	call := newCall(j.plugin.places, 0, jobCtx)
	call.watch()
	// It stays the call of the runtime, so that a function that goes on cannot use
	// fetch or $mailer.
	rt.call.Store(call)

	err = j.invoke(rt, call, map[string]any{
		"name": j.name, "scheduledAt": scheduledAt, "lastSuccessAt": optionalTime(lastSuccessAt),
	})
	// The requests that still run use the runtime.
	if unfinished := call.end(); unfinished && err == nil {
		j.plugin.warnUnfinished(j.function)
	}

	return rt.refusedError(err)
}

func optionalTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}

	return t
}

func (j *Job) invoke(rt *pluginRuntime, call *call, job map[string]any) error {
	ctx := rt.Context()
	script, err := ctx.Eval("job.js", qjs.Code(jobScript))
	if err != nil {
		return err
	}
	defer script.Free()

	args := []*qjs.Value{ctx.Global().GetPropertyStr("defaultExports"), ctx.NewString(j.function)}
	defer func() {
		for _, arg := range args {
			arg.Free()
		}
	}()
	values := []any{rt.context, job}
	if limits := j.plugin.limits; limits != nil {
		if values, err = limits.args(values); err != nil {
			return err
		}
	}
	for _, value := range values {
		arg, err := qjs.ToJsValue(ctx, value)
		if err != nil {
			return err
		}
		args = append(args, arg)
	}
	args = append(args, ctx.Function(func(this *qjs.This) (*qjs.Value, error) {
		call.running.Go(func() {
			// The runtime can be stopped at any time, for example by std.exit.
			defer func() { _ = recover() }()

			<-call.ctx.Done()
			_ = this.Promise().Resolve(ctx.NewUndefined())
		})
		return nil, nil
	}, true))

	promise, err := ctx.Invoke(script, ctx.Global(), args...)
	if err != nil {
		return err
	}
	if !promise.IsPromise() {
		return errors.New("the plugin has replaced Promise")
	}

	// Await frees the promise.
	result, err := promise.Await()
	if err != nil {
		return err
	}
	result.Free()

	return nil
}
