package plugins

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
)

// limitedContext is a context without a request, such as the one of a job.
type limitedContext struct {
	source context.Context
	limits *limiter
}

func (c *limitedContext) Deadline() (time.Time, bool) { return c.source.Deadline() }
func (c *limitedContext) Done() <-chan struct{}       { return c.source.Done() }
func (c *limitedContext) Err() error                  { return c.source.Err() }

// Value is only for scripts. Go code gets the original context, see limitedDB.
func (c *limitedContext) Value(key any) any {
	value, err := c.limits.limit(c.source.Value(key))
	if err != nil {
		return nil
	}

	return value
}

func (c *limitedContext) User() (any, error) {
	if source, ok := c.source.(interface{ User() *fs.User }); ok {
		return c.limits.limit(source.User())
	}

	return nil, nil
}

// limitedRequest is the context of a request.
type limitedRequest struct {
	context limitedContext
	request fs.Context
}

func (r *limitedRequest) Deadline() (time.Time, bool) { return r.context.Deadline() }
func (r *limitedRequest) Done() <-chan struct{}       { return r.context.Done() }
func (r *limitedRequest) Err() error                  { return r.context.Err() }
func (r *limitedRequest) Value(key any) any           { return r.context.Value(key) }
func (r *limitedRequest) User() (any, error)          { return r.context.User() }

func (r *limitedRequest) TraceID() string           { return r.request.TraceID() }
func (r *limitedRequest) AuthToken() string         { return r.request.AuthToken() }
func (r *limitedRequest) Args() map[string]string   { return r.request.Args() }
func (r *limitedRequest) Next() error               { return r.request.Next() }
func (r *limitedRequest) Redirect(url string) error { return r.request.Redirect(url) }
func (r *limitedRequest) Logger() (any, error)      { return r.context.limits.limit(r.request.Logger()) }
func (r *limitedRequest) Resource() (any, error)    { return r.context.limits.limit(r.request.Resource()) }
func (r *limitedRequest) Arg(name string, defaults ...string) string {
	return r.request.Arg(name, defaults...)
}

func (r *limitedRequest) ArgInt(name string, defaults ...int) int {
	return r.request.ArgInt(name, defaults...)
}

func (r *limitedRequest) Local(name string, values ...any) (any, error) {
	return r.context.limits.limit(r.request.Local(name, unlimitedList(values)...))
}

func (r *limitedRequest) Payload() (*limitedEntity, error) {
	payload, err := r.request.Payload()
	return r.context.limits.entity(payload), err
}

func (r *limitedRequest) Result(results ...*fs.Result) (any, error) {
	for _, result := range results {
		if result != nil {
			result.Data = unlimited(result.Data)
		}
	}

	return r.context.limits.limit(r.request.Result(results...))
}

// Files returns the data of the uploaded files. A script can not read them, so they are
// closed.
func (r *limitedRequest) Files() (_ any, err error) {
	files, err := r.request.Files()
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		err = errors.Join(err, file.Close())
	}
	if err != nil {
		return nil, err
	}

	return r.context.limits.limit(files)
}

type limitedEntity struct {
	source *entity.Entity
	limits *limiter
}

func (e *limitedEntity) Set(name string, value any) *limitedEntity {
	e.source.Set(name, unlimited(value))
	return e
}

func (e *limitedEntity) Get(name string, defaults ...any) (any, error) {
	return e.limits.limit(e.source.Get(name, defaults...))
}

func (e *limitedEntity) ToJSON() (string, error) { return e.source.ToJSON() }

// ToMap has the type that plainObject expects.
func (e *limitedEntity) ToMap() map[string]any {
	limited, err := e.limits.limit(e.source.ToMap())
	if err != nil {
		return nil
	}

	return limited.(map[string]any)
}

type limitedResult struct{ source sql.Result }

func (r *limitedResult) LastInsertId() (int64, error) { return r.source.LastInsertId() }
func (r *limitedResult) RowsAffected() (int64, error) { return r.source.RowsAffected() }

type limitedLogger struct{ source logger.Logger }

func (l *limitedLogger) Info(values ...any)   { l.source.Info(unlimitedList(values)...) }
func (l *limitedLogger) Error(values ...any)  { l.source.Error(unlimitedList(values)...) }
func (l *limitedLogger) Debug(values ...any)  { l.source.Debug(unlimitedList(values)...) }
func (l *limitedLogger) Fatal(values ...any)  { l.source.Fatal(unlimitedList(values)...) }
func (l *limitedLogger) Warn(values ...any)   { l.source.Warn(unlimitedList(values)...) }
func (l *limitedLogger) Panic(values ...any)  { l.source.Panic(unlimitedList(values)...) }
func (l *limitedLogger) DPanic(values ...any) { l.source.DPanic(unlimitedList(values)...) }

func (l *limitedLogger) Infof(format string, values ...any) {
	l.source.Infof(format, unlimitedList(values)...)
}

func (l *limitedLogger) Errorf(format string, values ...any) {
	l.source.Errorf(format, unlimitedList(values)...)
}

func (l *limitedLogger) WithContext(context map[string]any, callerSkips ...int) *limitedLogger {
	return &limitedLogger{l.source.WithContext(unlimitedMap(context), callerSkips...)}
}
