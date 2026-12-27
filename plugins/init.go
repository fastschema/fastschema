package plugins

import (
	"fmt"
	"time"

	"github.com/fastschema/qjs"
)

// asyncInitTimeout is how long the start of the app waits for an async Init. Without
// a limit, a promise that never settles would keep the app from starting.
var asyncInitTimeout = time.Minute

// limitScript creates a promise that is rejected if the given one takes too long.
const limitScript = `(promise, ms) => {
	let timer;
	const limit = new Promise((_, reject) => {
		timer = setTimeout(() => reject(new Error('the promise did not settle within ' + ms / 1000 + ' seconds')), ms);
	});
	return Promise.race([promise, limit]).finally(() => clearTimeout(timer));
}`

// prepareInit must run before the functions of the plugin, because Eval waits for all
// their timers and promises.
func (p *Plugin) prepareInit() (err error) {
	p.limitInit, err = p.runtime.Context().Eval("init.js", qjs.Code(limitScript))

	return err
}

// Init calls the function Init of the plugin, if there is one. It waits until an
// async function has ended.
func (p *Plugin) Init() (err error) {
	defaultExports := p.runtime.Context().Global().GetPropertyStr("defaultExports")
	jsInit := defaultExports.GetPropertyStr("Init")
	if jsInit.IsUndefined() {
		return nil
	}

	if !jsInit.IsFunction() {
		return fmt.Errorf("%s/plugin.js Plugin export 'Init' is not a function", p.name)
	}

	call := newCall(p.places, 0)
	p.runtime.call.Store(call)
	defer func() {
		if call.end() && err == nil {
			p.warnUnfinished("Init")
		}
		p.runtime.call.Store(nil)
	}()

	result, err := defaultExports.Invoke("Init", map[string]any{
		"resources": NewResource(p.app.Resources().Resource, p),
	})
	if err != nil {
		return err
	}
	defer result.Free()

	if !result.IsPromise() {
		return nil
	}

	if err := p.awaitInit(result); err != nil {
		return fmt.Errorf("plugin %s: Init: %w", p.name, err)
	}

	return nil
}

func (p *Plugin) awaitInit(promise *qjs.Value) error {
	ctx := p.runtime.Context()
	limited, err := ctx.Invoke(p.limitInit, ctx.Global(), promise, ctx.NewInt64(asyncInitTimeout.Milliseconds()))
	if err != nil {
		return err
	}

	// Await frees the promise.
	result, err := limited.Await()
	if err != nil {
		return err
	}
	result.Free()

	return nil
}
