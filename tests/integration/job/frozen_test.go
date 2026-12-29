package job

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	jobservice "github.com/fastschema/fastschema/services/job"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The connections to the database stay open, but it does not answer. That is different
// from an error, because only the limits of the app end a statement.
func testDatabaseDoesNotAnswer(t *testing.T, d *database) {
	if d.config.Driver == "sqlite" {
		t.Skip("there is no connection")
	}
	w := newWorld()
	config, p := throughProxy(t, d.config)
	client := u.Must(entdbadapter.NewClient(config, d.sb))
	t.Cleanup(func() { _ = client.Close() })
	job := d.newJob("* * * * *", "busy", func(ctx context.Context) error { <-ctx.Done(); return context.Cause(ctx) })
	i := startInstance(t, client, w.clock(0), 4, job, d.newJob("* * * * *", "idle", nil))
	w.add(time.Minute)
	w.until(t, func() bool { return len(job.all()) == 1 && d.row(t, "idle").State == "success" }, "runs")

	// Both schedules and the renewal of the lease have a statement that waits.
	p.freeze()
	w.add(time.Minute)
	w.settle()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	begin := time.Now()
	i.StopScheduling()
	assert.Less(t, time.Since(begin), time.Second, "the HTTP server has to wait")
	i.Stop(ctx)
	// One second is the context, three are for the end of the run. The queries have a
	// limit of ten seconds of their own.
	assert.Less(t, time.Since(begin), 8*time.Second)
	assert.Len(t, job.all(), 1)
}

// TestShutdownWithoutAnswers checks the complete app: the HTTP server must be stopped, also
// if every statement of the app hangs.
func TestShutdownWithoutAnswers(t *testing.T) {
	forEachServer(t, func(t *testing.T, d *database) {
		clearEnvs(t)
		dir := t.TempDir()
		plugin := filepath.Join(dir, "data", "plugins", "minute")
		require.NoError(t, u.MkDirs(plugin))
		require.NoError(t, os.WriteFile(filepath.Join(plugin, "plugin.js"), []byte(`
			const wait = () => new Promise(() => {});
			const Config = config => { config.AddJob({ name: 'wait', schedule: '* * * * *', run: wait }); };
			export default { Config, wait };
		`), 0o600))

		config, p := throughProxy(t, d.config)
		config.Hooks, config.MigrationDir = nil, filepath.Join(dir, "data", "migrations")
		log := logger.CreateMockLogger(true)
		config.Logger = log
		port := freePort(t)
		app, err := fastschema.New(&fs.Config{
			Dir: dir, Port: port, HideResourcesInfo: true, Logger: log, DBConfig: config, ShutdownTimeout: 2,
			WebhookConfig: &fs.WebhookConfig{Enabled: true},
		})
		require.NoError(t, err)
		w := newWorld()
		app.Services().Job().Configure(nil, jobservice.Options{Clock: w.clock(0)})
		stopped, answers := startServer(t, app, port)

		w.until(t, func() bool { return w.clocks[0].waiting.Load() > 0 }, "the schedule waits")

		p.freeze()
		w.add(time.Minute)
		// The sender of the webhooks looks for messages every few seconds.
		time.Sleep(3 * time.Second)
		begin := time.Now()
		result := make(chan error, 1)
		go func() { result <- app.Shutdown() }()
		require.Eventually(t, func() bool { return !answers() }, 5*time.Second, 20*time.Millisecond, "the HTTP server still answers")
		select {
		case <-result:
			t.Logf("the shutdown took %s", time.Since(begin).Round(10*time.Millisecond))
		case <-time.After(30 * time.Second): // some statements of other services have ten seconds
			t.Fatal("the shutdown hangs")
		}
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("Start does not return")
		}
	})
}

func clearEnvs(t *testing.T) {
	t.Helper()
	for _, name := range []string{"MAIL", "AUTH", "STORAGE", "APP_DIR", "DB_DRIVER", "DB_MIGRATION_MODE"} {
		t.Setenv(name, "")
	}
}

// startServer returns the result of Start, and whether the server still answers.
func startServer(t *testing.T, app *fastschema.App, port string) (stopped chan error, answers func() bool) {
	t.Helper()
	stopped = make(chan error, 1)
	go func() { stopped <- app.Start() }()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	answers = func() bool {
		resp, err := client.Get("http://127.0.0.1:" + port + "/")
		return err == nil && resp.Body.Close() == nil
	}
	require.Eventually(t, answers, 30*time.Second, 20*time.Millisecond)
	return stopped, answers
}

// forEachServer runs a test with an empty database of each database server.
func forEachServer(t *testing.T, test func(t *testing.T, d *database)) {
	t.Helper()
	run := func(name string, connect func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			migrationDir := filepath.Join(dir, "data", "migrations")
			require.NoError(t, u.MkDirs(migrationDir))
			client := connect(t, u.Must(schema.NewBuilderFromDir(dir, fs.SystemSchemaTypes...)), migrationDir).C
			test(t, &database{first: client, config: client.Config()})
		})
	}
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

func freePort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	return port
}
