package fastschema

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
)

func newTestReadiness(ping func(context.Context) error) (*readiness, *[]error) {
	reports := &[]error{}
	return &readiness{
		ping:   ping,
		report: func(err error) { *reports = append(*reports, err) },
	}, reports
}

func TestReadinessSharesOneCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var pings, ready atomic.Int64
		r, _ := newTestReadiness(func(context.Context) error {
			pings.Add(1)
			time.Sleep(time.Second)
			return nil
		})

		probe := func() {
			var probes sync.WaitGroup
			for range 500 {
				probes.Go(func() {
					if r.check() {
						ready.Add(1)
					}
				})
			}
			probes.Wait()
		}
		probe()
		probe()
		assert.EqualValues(t, 1, pings.Load(), "the result is used again")
		time.Sleep(readyReuse)
		probe()
		assert.EqualValues(t, 2, pings.Load())
		assert.EqualValues(t, 1500, ready.Load())
	})
}

func TestReadinessTimeout(t *testing.T) {
	failed := errors.New("no connection")

	t.Run("the check is canceled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, reports := newTestReadiness(func(ctx context.Context) error {
				<-ctx.Done()
				return failed
			})
			start := time.Now()
			assert.False(t, r.check())
			assert.Equal(t, readyTimeout, time.Since(start))
			assert.Equal(t, []error{failed}, *reports)
		})
	})

	t.Run("the check does not end", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var pings atomic.Int64
			end := make(chan struct{})
			r, reports := newTestReadiness(func(context.Context) error {
				pings.Add(1)
				<-end
				return nil
			})
			assert.False(t, r.check())
			start := time.Now()
			for range 10 {
				assert.False(t, r.check())
			}
			assert.Zero(t, time.Since(start), "only the first probes wait")
			assert.EqualValues(t, 1, pings.Load(), "checks that hang must not pile up")
			assert.Equal(t, []error{errReadyTimeout}, *reports)

			close(end)
			synctest.Wait()
			assert.True(t, r.check())
			assert.Equal(t, []error{errReadyTimeout, nil}, *reports)
		})
	})
}

func TestReadinessReports(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failed := errors.New("no connection")
		var result error
		r, reports := newTestReadiness(func(context.Context) error { return result })
		probe := func(seconds int) {
			for range seconds {
				assert.Equal(t, result == nil, r.check())
				time.Sleep(readyReuse)
			}
		}

		probe(5)
		assert.Empty(t, *reports)

		result = failed
		probe(60)
		assert.Equal(t, []error{failed}, *reports)
		probe(1)
		assert.Equal(t, []error{failed, failed}, *reports, "a long outage is repeated once a minute")

		result = nil
		probe(5)
		assert.Equal(t, []error{failed, failed, nil}, *reports)
	})
}

type fakeClient struct {
	db.Client

	query func() error
}

func (c *fakeClient) DB() *sql.DB { return nil }

func (c *fakeClient) Query(context.Context, string, ...any) ([]*entity.Entity, error) {
	return nil, c.query()
}

func TestPingDB(t *testing.T) {
	closed := errors.New("closed")
	app := &App{config: &fs.Config{}}
	app.config.DB = &fakeClient{query: func() error { return closed }}
	assert.ErrorIs(t, app.pingDB(t.Context()), closed)

	// A custom client can close the old connections when it is replaced.
	app.config.DB = &fakeClient{query: func() error {
		app.config.DB = &fakeClient{query: func() error { return nil }}
		return closed
	}}
	assert.NoError(t, app.pingDB(t.Context()))

	app.config.DB = &fakeClient{query: func() error { panic("broken client") }}
	assert.ErrorContains(t, app.pingDB(t.Context()), "broken client")
}
