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
	"github.com/fastschema/fastschema/logger"
	"github.com/stretchr/testify/assert"
)

func newTestReadiness(ping func(context.Context) error) (*readiness, *[]error) {
	reports := &[]error{}
	client := &fakeClient{query: ping}
	return &readiness{
		client: func() db.Client { return client },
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

func TestReadinessReportsUnstableDatabase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failed := errors.New("no connection")
		probes := 0
		r, reports := newTestReadiness(func(context.Context) error {
			if probes++; probes%2 == 1 {
				return failed
			}
			return nil
		})
		probe := func(seconds int) {
			for range seconds {
				r.check()
				time.Sleep(readyReuse)
			}
		}

		probe(60)
		assert.Equal(t, []error{failed, nil}, *reports)
		probe(60)
		assert.Equal(t, []error{failed, nil, failed, nil}, *reports)
	})
}

// The shutdown closes the database, which can end a check that is running.
func TestReadinessDuringShutdown(t *testing.T) {
	for name, result := range map[string]error{"failure": errors.New("closed"), "success": nil} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				log := logger.CreateMockLogger(true)
				app := &App{shutdownDone: make(chan struct{}), config: &fs.Config{Logger: log}}
				closed := make(chan struct{})
				app.config.DB = &fakeClient{
					query: func(context.Context) error {
						<-closed
						return result
					},
					close: func() { close(closed) },
				}
				app.readiness = &readiness{client: app.DB, report: app.reportReadiness}

				ready := make(chan bool)
				go func() { ready <- app.isReady() }()
				synctest.Wait()
				assert.NoError(t, app.Shutdown())
				assert.False(t, <-ready)
				assert.Empty(t, log.Messages, "a shutdown is not a failure")
			})
		})
	}
}

type fakeClient struct {
	db.Client

	query func(context.Context) error
	close func()
}

func (c *fakeClient) DB() *sql.DB { return nil }

func (c *fakeClient) Query(ctx context.Context, _ string, _ ...any) ([]*entity.Entity, error) {
	return nil, c.query(ctx)
}

func (c *fakeClient) Close() error {
	c.close()
	return nil
}

func TestReadinessAfterReload(t *testing.T) {
	failed := errors.New("closed")
	works := &fakeClient{query: func(context.Context) error { return nil }}

	t.Run("the check of the old client hangs", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var pings atomic.Int64
			end := make(chan struct{})
			hangs := &fakeClient{query: func(context.Context) error {
				pings.Add(1)
				<-end
				return failed
			}}
			var client atomic.Pointer[fakeClient]
			r, reports := newTestReadiness(nil)
			r.client = func() db.Client { return client.Load() }

			for range 3 {
				client.Store(hangs)
				assert.False(t, r.check())
				client.Store(works)
				start := time.Now()
				assert.True(t, r.check())
				assert.Zero(t, time.Since(start))
				time.Sleep(readyReuse)
			}
			assert.EqualValues(t, 1, pings.Load(), "checks that hang must not pile up")
			assert.Equal(t, []error{errReadyTimeout, nil}, *reports)

			time.Sleep(readyReportEvery)
			close(end)
			synctest.Wait()
			assert.Equal(t, []error{errReadyTimeout, nil}, *reports, "the old client does not matter")
			assert.True(t, r.check())
			assert.Len(t, r.checks, 1, "the old client is not kept")
		})
	})

	// The reload closes the old client.
	t.Run("the check of the old client fails", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var client atomic.Pointer[fakeClient]
			client.Store(&fakeClient{query: func(context.Context) error {
				client.Store(works)
				return failed
			}})
			r, reports := newTestReadiness(nil)
			r.client = func() db.Client { return client.Load() }
			assert.True(t, r.check())
			assert.Empty(t, *reports)
		})
	})
}

// uncomparableClient panics if it is compared or used as the key of a map.
type uncomparableClient struct {
	*fakeClient

	_ []string
}

func TestReadinessWithUncomparableClient(t *testing.T) {
	for _, result := range []error{nil, errors.New("no connection")} {
		r, _ := newTestReadiness(nil)
		r.client = func() db.Client {
			return uncomparableClient{fakeClient: &fakeClient{query: func(context.Context) error { return result }}}
		}
		assert.Equal(t, result == nil, r.check())
	}
}

func TestPingClientRecovers(t *testing.T) {
	client := &fakeClient{query: func(context.Context) error { panic("broken client") }}
	assert.ErrorContains(t, pingClient(t.Context(), client), "broken client")
}
