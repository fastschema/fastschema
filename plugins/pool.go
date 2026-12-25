package plugins

import "github.com/fastschema/qjs"

const (
	// maxIdleRuntimes is the number of runtimes that are kept for the next calls.
	maxIdleRuntimes = 10

	// maxRuntimeCalls is the number of calls after which a runtime is replaced. A
	// runtime keeps the Go values that JS functions received until it is closed.
	maxRuntimeCalls = 200
)

type pooledRuntime struct {
	*qjs.Runtime

	calls int
}

// runtimePool holds idle runtimes. Unlike qjs.Pool, it also replaces old ones.
type runtimePool struct {
	idle   chan *pooledRuntime
	create func() (*qjs.Runtime, error)
}

func newRuntimePool(create func() (*qjs.Runtime, error)) *runtimePool {
	return &runtimePool{idle: make(chan *pooledRuntime, maxIdleRuntimes), create: create}
}

// get returns an idle runtime, or a new one. Only the caller can use it until put.
func (p *runtimePool) get() (*pooledRuntime, error) {
	select {
	case rt := <-p.idle:
		// The runtime can be used by another thread than before.
		rt.Call("QJS_UpdateStackTop", rt.Raw())
		return rt, nil
	default:
	}

	rt, err := p.create()
	if err != nil {
		return nil, err
	}

	return &pooledRuntime{Runtime: rt}, nil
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
