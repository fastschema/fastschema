package plugins

import (
	"context"
	stderrors "errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/qjs"
)

// pluginRuntime is a runtime with the globals of a plugin.
type pluginRuntime struct {
	*qjs.Runtime

	plugin  *Plugin
	context context.Context      // of $context, or nil for one without an end
	call    atomic.Pointer[call] // nil if no function runs that can wait for requests

	// refused is the last error for broken rules of fields, see refusedError.
	refused atomic.Pointer[errors.Error]
}

// refusedError returns the error of the database if the script failed because of it. A
// script can throw another error with its text, but clients need the status and the
// invalid fields.
func (r *pluginRuntime) refusedError(err error) error {
	refused := r.refused.Swap(nil)
	if refused != nil && err != nil && strings.Contains(err.Error(), refused.Error()) {
		return refused
	}

	return err
}

// bodyError is refusedError for the body of the request.
func bodyError(request context.Context, err error) error {
	refused := restfulresolver.BodyError(request)
	if refused != nil && err != nil && strings.Contains(err.Error(), refused.Error()) {
		return refused
	}

	return err
}

// replacedError returns the error without its Go error if the script has replaced the
// message, because the answer would have the message and the status of the Go error.
func replacedError(err error) error {
	if cause := stderrors.Unwrap(err); cause != nil && !strings.Contains(err.Error(), cause.Error()) {
		return stderrors.New(err.Error())
	}

	return err
}

func (r *pluginRuntime) setGlobals() error {
	ctx, app := r.Context(), r.plugin.app

	ctx.SetFunc("$context", func(*qjs.This) (*qjs.Value, error) {
		if r.context == nil {
			return ctx.NewProxyValue(context.Background()), nil
		}
		return ctx.NewProxyValue(r.context), nil
	})

	ctx.SetFunc("$db", func(*qjs.This) (*qjs.Value, error) {
		pluginDB := NewDB(app.DB)
		pluginDB.refused = r.refused.Store
		if limits := r.plugin.limits; limits != nil {
			return qjs.ToJsValue(ctx, &limitedDB{pluginDB, limits})
		}
		return qjs.ToJsValue(ctx, pluginDB)
	})

	ctx.SetFunc("$logger", func(this *qjs.This) (*qjs.Value, error) {
		if limits := r.plugin.limits; limits != nil {
			limited, err := limits.limit(app.Logger())
			if err != nil {
				return nil, err
			}
			return qjs.ToJsValue(this.Context(), limited)
		}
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
