package job

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rootContext is the request of a root user to start a job.
type rootContext struct {
	fs.Context

	ctx  context.Context
	args map[string]string
}

func (c *rootContext) Deadline() (time.Time, bool)         { return c.ctx.Deadline() }
func (c *rootContext) Done() <-chan struct{}               { return c.ctx.Done() }
func (c *rootContext) Err() error                          { return c.ctx.Err() }
func (c *rootContext) Value(key any) any                   { return c.ctx.Value(key) }
func (c *rootContext) Arg(name string, _ ...string) string { return c.args[name] }
func (c *rootContext) User() *fs.User {
	return &fs.User{Username: "root", Roles: []*fs.Role{{Name: "admin", Root: true}}}
}

func (d *database) startByHand(t *testing.T, i *instance, name string) error {
	t.Helper()
	_, err := i.Run(&rootContext{ctx: t.Context(), args: map[string]string{"plugin": d.plugin, "name": name}}, nil)
	return err
}

// Between the query of a start by hand and its claim, the run of another instance ends.
func testStartWhileARunEnds(t *testing.T, d *database) {
	w := newWorld()
	job := d.newJob("0 0 1 1 *", "hand", nil)
	i := startInstance(t, d.first, w.clock(0), 4, job)
	require.NoError(t, d.startByHand(t, i, "hand"))
	w.idle(t, d)

	// The other run was there when the row was read, or it has begun after that.
	success := start.Add(29 * time.Second)
	ended := fmt.Sprintf("lease = '', lease_until = 0, state = 'success', started_at = %d, finished_at = %d, last_success_at = %d",
		success.UnixMilli(), success.UnixMilli()+5, success.UnixMilli())
	d.exec(t, fmt.Sprintf("lease = 'other', state = 'running', finished_at = 0, lease_until = %d", start.Add(time.Hour).UnixMilli()))
	i.setDB(&lateClient{d.first, func() { d.exec(t, ended) }})
	assert.ErrorContains(t, d.startByHand(t, i, "hand"), "The job runs already")
	d.exec(t, "lease = '', lease_until = 0, state = 'success', finished_at = 1")
	i.setDB(&lateClient{d.first, func() { d.exec(t, ended) }})
	require.NoError(t, d.startByHand(t, i, "hand"))
	w.idle(t, d)
	require.Len(t, job.all(), 2)
	assert.True(t, success.Equal(job.all()[1].last), "lastSuccessAt is %s", job.all()[1].last)
	assert.Empty(t, i.log.with("warn:"))

	// An instance that has really stopped.
	d.exec(t, "lease = 'other', lease_until = 1, state = 'running', finished_at = 0")
	require.NoError(t, d.startByHand(t, i, "hand"))
	w.idle(t, d)
	assert.Len(t, i.log.with("the last run has no result, because its instance of the app has stopped"), 1)
}

// Hooks are for content. If they saw the statements of the jobs, an error of a hook would
// stop all jobs.
func testHooks(t *testing.T, d *database) {
	refuse := errors.New("refused by a hook")
	config := d.config.Clone()
	config.Hooks = func() *db.Hooks {
		return &db.Hooks{
			PreDBQuery:  []db.PreDBQuery{func(context.Context, *db.QueryOption) error { return refuse }},
			PostDBQuery: []db.PostDBQuery{func(context.Context, *db.QueryOption, []*entity.Entity) ([]*entity.Entity, error) { return nil, refuse }},
			PreDBExec:   []db.PreDBExec{func(context.Context, *db.QueryOption) error { return refuse }},
			PostDBExec:  []db.PostDBExec{func(context.Context, *db.QueryOption, sql.Result) error { return refuse }},
		}
	}
	client := u.Must(entdbadapter.NewClient(config, d.sb))
	t.Cleanup(func() { _ = client.Close() })
	_, err := client.Exec(t.Context(), "SELECT 1")
	require.ErrorIs(t, err, refuse, "the hooks work")

	w, job := newWorld(), d.newJob("* * * * *", "hooked", nil)
	i := startInstance(t, client, w.clock(0), 4, job)
	w.add(time.Minute)
	w.until(t, func() bool { return d.row(t, "hooked").State == "success" }, "run")
	list, err := i.List(&rootContext{ctx: t.Context()}, nil)
	require.NoError(t, err)
	assert.Equal(t, "success", list.Items[0].State)
	assertNoErrors(t, i)
}

// A schedule can have no time for years, although it had one at the start.
func testNoMoreTimes(t *testing.T, d *database) {
	w, job := newWorld(), d.newJob("0 0 29 2 */7", "rare", nil)
	i := startInstance(t, d.first, w.clock(0), 4, job)
	w.settle()
	assert.Empty(t, i.log.with("warn:"))
	w.add(time.Date(2032, 2, 29, 0, 0, 0, 0, time.UTC).Sub(i.now(w)))
	w.until(t, func() bool { return d.row(t, "rare").State == "success" }, "run")
	assert.Len(t, job.all(), 1)
	w.until(t, func() bool { return len(i.log.with("job rare: it does not run anymore")) == 1 }, "warning")
}

func (i *instance) now(w *world) time.Time { return w.clocks[0].Now() }

// countingClient counts the statements and the questions for a table.
type countingClient struct {
	db.Client

	calls *[]string
}

func (c *countingClient) HasTable(_ context.Context, name string) (bool, error) {
	*c.calls = append(*c.calls, "HasTable "+name)
	return false, nil
}

// An app without jobs must not ask for their table, which can be missing.
func testWithoutJobs(t *testing.T, d *database) {
	calls := []string{}
	i := startInstance(t, &countingClient{d.first, &calls}, newWorld().clock(0), 4)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	i.Stop(ctx)
	assert.Empty(t, strings.Join(calls, ", "))
	assert.Empty(t, i.log.with(""))
}
