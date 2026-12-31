package plugins

import "runtime"

const (
	// maxIdleRuntimes is the number of runtimes that are kept for the next calls.
	maxIdleRuntimes = 10

	// maxRuntimeCalls is the number of calls after which a runtime is replaced. This
	// frees what a plugin collects in its global variables, because the memory of a
	// runtime has no limit. A new runtime needs a few milliseconds.
	maxRuntimeCalls = 1000
)

type pooledRuntime struct {
	*pluginRuntime

	calls int
}

// runtimePool holds idle runtimes. Unlike qjs.Pool, it also replaces old ones.
type runtimePool struct {
	idle   chan *pooledRuntime
	create func() (*pluginRuntime, error)
	// creating limits how many runtimes are created at the same time. This only needs
	// the CPU, so more of them are not faster. Most calls are short, and the others can
	// use their runtimes instead of new ones.
	creating chan struct{}
}

func newRuntimePool(create func() (*pluginRuntime, error)) *runtimePool {
	return &runtimePool{
		idle:     make(chan *pooledRuntime, maxIdleRuntimes),
		create:   create,
		creating: make(chan struct{}, runtime.GOMAXPROCS(0)),
	}
}

// get returns an idle runtime, or a new one. Only the caller can use it until put.
func (p *runtimePool) get() (*pooledRuntime, error) {
	select {
	case rt := <-p.idle:
		return rt.reuse(), nil
	default:
	}

	select {
	case rt := <-p.idle:
		return rt.reuse(), nil
	case p.creating <- struct{}{}:
	}
	defer func() { <-p.creating }()

	rt, err := p.create()
	if err != nil {
		return nil, err
	}

	return &pooledRuntime{pluginRuntime: rt}, nil
}

// reuse must be called before the next call, which can run in another thread.
func (rt *pooledRuntime) reuse() *pooledRuntime {
	rt.Call("QJS_UpdateStackTop", rt.Raw())
	return rt
}

// put gives a runtime back. It closes the runtime if it is old, if the pool is full
// or if a call was aborted, because no other call can use the runtime after that.
func (p *runtimePool) put(rt *pooledRuntime) {
	if rt.calls++; rt.calls < maxRuntimeCalls && rt.IsUsable() {
		select {
		case p.idle <- rt:
			return
		default:
		}
	}

	rt.Close()
}
