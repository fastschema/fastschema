package plugins

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sync/atomic"

	"github.com/fastschema/qjs"
)

// pluginRuntime is a runtime with the globals of a plugin.
type pluginRuntime struct {
	*qjs.Runtime

	plugin *Plugin
	call   atomic.Pointer[call] // nil if no function runs that can wait for requests
}

func (r *pluginRuntime) setGlobals() error {
	ctx, app := r.Context(), r.plugin.app

	ctx.SetFunc("$context", func(*qjs.This) (*qjs.Value, error) {
		return ctx.NewProxyValue(context.Background()), nil
	})

	ctx.SetFunc("$db", func(*qjs.This) (*qjs.Value, error) {
		return qjs.ToJsValue(ctx, NewDB(app.DB))
	})

	ctx.SetFunc("$logger", func(this *qjs.This) (*qjs.Value, error) {
		return qjs.ToJsValue(this.Context(), app.Logger())
	})

	ctx.SetFunc("$mailer", func(*qjs.This) (*qjs.Value, error) {
		if !r.plugin.access.mail {
			return nil, errMailOff
		}
		return qjs.ToJsValue(ctx, &Mailer{runtime: r})
	})

	ctx.SetFunc("$files", func(*qjs.This) (*qjs.Value, error) {
		return qjs.ToJsValue(ctx, &Files{app: app})
	})

	ctx.SetFunc("$secret", func(this *qjs.This) (*qjs.Value, error) {
		name := ""
		if args := this.Args(); len(args) > 0 {
			name = args[0].String()
		}
		if !slices.Contains(r.plugin.access.secrets, name) {
			return nil, fmt.Errorf("$secret: %q is not permitted by APP_PLUGIN_SECRETS", name)
		}

		value, ok := os.LookupEnv(name)
		if !ok {
			return ctx.NewUndefined(), nil
		}
		return ctx.NewString(value), nil
	})

	return r.setFetch()
}
