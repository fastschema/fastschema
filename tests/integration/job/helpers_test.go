package job

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/cron"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	jobservice "github.com/fastschema/fastschema/services/job"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// world is the time that all instances of a test share.
type world struct {
	mu     sync.Mutex
	now    time.Time
	wake   chan struct{}
	clocks []clock
}

func newWorld() *world {
	return &world{now: start.Add(30 * time.Second), wake: make(chan struct{})}
}

// add moves the time and wakes everything that waits. The code under test looks at the
// clock again, so waking it too early changes nothing.
func (w *world) add(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.now = w.now.Add(d)
	for _, c := range w.clocks {
		c.waiting.Store(0)
	}
	close(w.wake)
	w.wake = make(chan struct{})
}

// until waits for a condition while the time stands still.
func (w *world) until(t *testing.T, condition func() bool, message string, args ...any) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			require.Fail(t, "timeout: "+fmt.Sprintf(message, args...))
		}
		w.add(0)
		time.Sleep(5 * time.Millisecond)
	}
}

// idle waits until each instance has seen the time and has nothing to do but to wait for
// the next time of its jobs, except for the jobs that are named.
func (w *world) idle(t *testing.T, d *database, running ...any) {
	t.Helper()
	isIdle := func() bool {
		if !w.waiting() {
			return false
		}
		rows, err := db.Builder[*fs.PluginJob](d.first).Where(db.EQ("plugin", d.plugin), db.GT("lease_until", 0)).Get(context.Background())
		return err == nil && !slices.ContainsFunc(rows, func(row *fs.PluginJob) bool { return !slices.Contains(running, any(row.Name)) })
	}
	// In the first round, the lease of a run that ends can look like a waiting job.
	w.until(t, func() bool { return isIdle() && isIdle() }, "the instances are busy")
}

// waiting returns whether each instance has seen the time and only waits for a later one.
func (w *world) waiting() bool {
	w.add(0)
	// Each change of the time also renews the leases. On a busy machine, the statement for
	// that takes longer than one step.
	for range 200 {
		time.Sleep(5 * time.Millisecond)
		if !slices.ContainsFunc(w.clocks, func(c clock) bool { return c.waiting.Load() < c.idle.Load() }) {
			return true
		}
	}
	return false
}

// settle gives the instances time to do something wrong.
func (w *world) settle() {
	for range 20 {
		w.add(0)
		time.Sleep(10 * time.Millisecond)
	}
}

// clock is the time of an instance, which differs from the one of the others.
type clock struct {
	*world

	offset  time.Duration
	waiting *atomic.Int64 // calls of After since the last change of the time
	idle    *atomic.Int64 // calls of an instance that waits for the next time
}

func (w *world) clock(offset time.Duration) clock {
	c := clock{world: w, offset: offset, waiting: &atomic.Int64{}, idle: &atomic.Int64{}}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.clocks = append(w.clocks, c)
	return c
}

func (c clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now.Add(c.offset)
}

func (c clock) After(time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waiting.Add(1)
	woken, wake := make(chan time.Time, 1), c.wake
	go func() {
		<-wake
		woken <- time.Time{}
	}()
	return woken
}

// testJob counts its runs. They end when fn returns, or at once without fn.
type testJob struct {
	name   string
	plugin string
	times  *cron.Schedule
	spec   string
	fn     func(ctx context.Context) error

	mu   *sync.Mutex
	runs *[]jobRun
}

type jobRun struct {
	at, last time.Time
}

func (d *database) newJob(spec, name string, fn func(ctx context.Context) error) testJob {
	return testJob{name: name, plugin: d.plugin, spec: spec, times: u.Must(cron.Parse(spec, time.UTC)), fn: fn, mu: &sync.Mutex{}, runs: &[]jobRun{}}
}

func (j testJob) Plugin() string                 { return j.plugin }
func (j testJob) Name() string                   { return j.name }
func (j testJob) Schedule() string               { return j.spec }
func (j testJob) Timezone() string               { return "UTC" }
func (j testJob) Timeout() time.Duration         { return time.Minute }
func (j testJob) Next(after time.Time) time.Time { return j.times.Next(after) }

func (j testJob) Run(ctx context.Context, at, last time.Time) error {
	j.mu.Lock()
	*j.runs = append(*j.runs, jobRun{at, last})
	j.mu.Unlock()
	if j.fn == nil {
		return nil
	}
	return j.fn(ctx)
}

func (j testJob) all() []jobRun {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]jobRun{}, *j.runs...)
}

// times of the runs as minutes after start.
func (j testJob) minutes() (minutes []int) {
	for _, run := range j.all() {
		minutes = append(minutes, int(run.at.Sub(start).Minutes()))
	}
	return minutes
}

type testLog struct {
	*logger.MockLogger

	mu    sync.Mutex
	lines []string
}

func (l *testLog) add(kind, line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, kind+": "+line)
}

func (l *testLog) Warn(args ...any)                { l.add("warn", fmt.Sprint(args...)) }
func (l *testLog) Errorf(text string, args ...any) { l.add("error", fmt.Sprintf(text, args...)) }

func (l *testLog) with(text string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return u.Filter(l.lines, func(line string) bool { return strings.Contains(line, text) })
}

// instance is what the service needs of an app.
type instance struct {
	*jobservice.JobService

	log *testLog

	mu     sync.Mutex
	client db.Client
}

func (i *instance) DB() db.Client {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.client
}

func (i *instance) setDB(client db.Client) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.client = client
}

func (i *instance) Logger() logger.Logger { return i.log }

func startInstance(t *testing.T, client db.Client, c clock, maxJobs int, jobs ...jobservice.Job) *instance {
	t.Helper()
	i := &instance{client: client, log: &testLog{MockLogger: logger.CreateMockLogger(true)}}
	i.JobService = jobservice.New(i)
	i.Configure(jobs, jobservice.Options{MaxJobs: maxJobs, Clock: c})
	c.idle.Store(int64(len(jobs)))
	i.Start()
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		i.Stop(ctx)
		if t.Failed() {
			t.Log(strings.Join(i.log.with(""), "\n"))
		}
	})
	return i
}

// row returns the state of a job. All tests of a database use the same table.
func (d *database) row(t *testing.T, name string) *fs.PluginJob {
	t.Helper()
	rows, err := db.Builder[*fs.PluginJob](d.first).Get(context.Background())
	require.NoError(t, err)
	for _, row := range rows {
		if row.Plugin == d.plugin && row.Name == name {
			return row
		}
	}
	return &fs.PluginJob{}
}

func (d *database) exec(t *testing.T, set string) {
	t.Helper()
	_, err := d.second.Exec(t.Context(), "UPDATE _plugin_job SET "+set+" WHERE plugin = '"+d.plugin+"'")
	require.NoError(t, err)
}

// start is just before the tests begin.
var start = time.Date(2026, 5, 4, 3, 0, 0, 0, time.UTC)

// database has the clients of two instances of an app, and the config for more.
type database struct {
	first, second db.Client
	plugin        string // of the test

	t      *testing.T // of all tests with this database
	config *db.Config
	sb     *schema.Builder
}

func (d *database) connect() db.Client {
	d.t.Helper()
	client, err := entdbadapter.NewClient(d.config.Clone(), d.sb)
	require.NoError(d.t, err)
	d.t.Cleanup(func() { _ = client.Close() })
	return client
}

// TestJobs runs all tests on all databases. The first one creates the table.
func TestJobs(t *testing.T) {
	run := func(name string, connect func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			schemaDir, migrationDir := filepath.Join(dir, "data", "schemas"), filepath.Join(dir, "data", "migrations")
			require.NoError(t, u.MkDirs(schemaDir, migrationDir))
			oldSchemas := u.Filter(fs.SystemSchemaTypes, func(s any) bool { _, isJob := s.(fs.PluginJob); return !isJob })
			require.Len(t, oldSchemas, len(fs.SystemSchemaTypes)-1)
			old := connect(t, u.Must(schema.NewBuilderFromDir(schemaDir, oldSchemas...)), migrationDir).C
			d := &database{
				first: old, plugin: "migration", t: t, config: old.Config(),
				sb: u.Must(schema.NewBuilderFromDir(schemaDir, fs.SystemSchemaTypes...)),
			}
			require.True(t, t.Run("migration", func(t *testing.T) { testMigration(t, d) }))

			d.second = d.connect()
			t.Run("killed", func(t *testing.T) {
				own := *d
				own.plugin = "killed-instance"
				testKilledInstance(t, &own)
			})
			t.Run("all", func(t *testing.T) {
				for name, test := range tests {
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						own := *d
						own.plugin = name
						test(t, &own)
					})
				}
			})
		})
	}

	run("sqlite", func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
		return h.NewSQLiteClient(t, "sqlite", filepath.Join(t.TempDir(), "job.db"), migrationDir, sb)
	})
	for _, cfg := range h.MysqlConfigs {
		run(cfg.Name, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
			return h.NewMySQLClient(t, cfg, sb, migrationDir)
		})
	}
	for _, cfg := range h.PostgresConfigs {
		run(cfg.Name, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
			return h.NewPostgresClient(t, cfg, sb, migrationDir)
		})
	}
}

func assertNoErrors(t *testing.T, instances ...*instance) {
	t.Helper()
	for _, i := range instances {
		assert.Empty(t, i.log.with("error:"))
	}
}

// until returns a function for a job that ends with the channel or with its context.
func until(release <-chan struct{}) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}
