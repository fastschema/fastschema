package fastschema_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withJobs adds a plugin whose functions run on January 1. The functions can use base,
// the URL of a server that never answers.
func withJobs(t *testing.T, functions map[string]string) func(config *fs.Config) {
	t.Helper()
	stop := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	t.Cleanup(func() {
		close(stop)
		server.Close()
	})

	code, config, exports := "const base = '"+server.URL+"';\n", "", ""
	for name, function := range functions {
		code += "const " + name + " = " + function + ";\n"
		config += "config.AddJob({ name: '" + name + "', schedule: '@yearly', run: " + name + ", timezone: 'Asia/Ho_Chi_Minh' });\n"
		exports += ", " + name
	}
	code += "const Config = config => {\n" + config + "};\nexport default { Config" + exports + " };\n"

	return func(config *fs.Config) {
		dir := filepath.Join(config.Dir, "data", "plugins", "my jobs")
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.js"), []byte(code), 0o600))
		config.OutboundConfig = &fs.OutboundConfig{AllowedNetworks: []string{"127.0.0.1"}}
		config.PluginConfig = &fs.PluginConfig{FetchHosts: []string{"*"}, FetchTimeout: 60}
	}
}

func (a *webhookApp) logged(text string) []*logger.MockLoggerMessage {
	return utils.Filter(a.log.Messages, func(m *logger.MockLoggerMessage) bool { return strings.Contains(m.String(), text) })
}

func jobPath(name string) string { return "/api/plugin/job/my%20jobs/" + name + "/run" }

func (a *webhookApp) job(name string) map[string]any {
	a.t.Helper()
	items, _ := a.ok("GET", "/api/plugin/job", nil).get("items").([]any)
	for _, item := range items {
		if job, _ := item.(map[string]any); job["name"] == name {
			return job
		}
	}
	require.Fail(a.t, "no job "+name)
	return nil
}

func (a *webhookApp) waitJob(name, state string) map[string]any {
	a.t.Helper()
	require.Eventually(a.t, func() bool { return a.job(name)["state"] == state }, 15*time.Second, 10*time.Millisecond, "%s: %v", name, a.job(name))
	return a.job(name)
}

func TestPluginJobRoutes(t *testing.T) {
	a := newWebhookApp(t, withJobs(t, map[string]string{
		"good": "async (context, job) => { $db().Create(context, 'article', { title: job.name, body: String(job.lastSuccessAt) }); }",
		"bad":  "() => { throw new Error('own error'); }",
		"slow": "() => new Promise(() => {})",
	}), func(config *fs.Config) {
		config.PluginConfig.MaxJobs, config.ShutdownTimeout = 1, 1
	}).start()

	job := a.job("good")
	next := time.Date(time.Now().Year(), 12, 31, 17, 0, 0, 0, time.UTC)
	if !next.After(time.Now()) {
		next = next.AddDate(1, 0, 0)
	}
	assert.Equal(t, map[string]any{
		"plugin": "my jobs", "name": "good", "schedule": "@yearly", "timezone": "Asia/Ho_Chi_Minh", "timeout": 60.0,
		"next_run_at": next.Format(time.RFC3339), "running": false, "state": "", "error": "", "duration_ms": 0.0,
		"scheduled_at": nil, "started_at": nil, "finished_at": nil, "last_success_at": nil,
	}, job)

	started := a.ok("POST", jobPath("good"), nil)
	assert.Equal(t, "running", started.text("state"))
	assert.Equal(t, true, started.get("running"))
	job = a.waitJob("good", "success")
	assert.Equal(t, false, job["running"])
	assert.NotNil(t, job["finished_at"])
	assert.Equal(t, job["started_at"], job["last_success_at"])
	assert.Equal(t, "good", a.ok("GET", "/api/content/article?sort=id", nil).text("items", 0, "title"))
	assert.Equal(t, "null", a.ok("GET", "/api/content/article?sort=id", nil).text("items", 0, "body"))

	a.ok("POST", jobPath("bad"), nil)
	job = a.waitJob("bad", "failed")
	assert.Contains(t, job["error"], "own error")
	assert.Nil(t, job["last_success_at"])
	assert.Len(t, a.logged("plugin my jobs: job bad: Error: own error"), 1)

	// The second one waits for the place of the first one.
	a.ok("POST", jobPath("slow"), nil)
	assert.Equal(t, "waiting", a.ok("POST", jobPath("good"), nil).text("state"))
	assert.Equal(t, true, a.job("good")["running"])
	for _, name := range []string{"slow", "good"} {
		assert.Equal(t, 409, a.send("POST", jobPath(name), a.root, nil).status, name)
	}
	assert.Equal(t, 404, a.send("POST", jobPath("unknown"), a.root, nil).status)
	assert.Equal(t, 404, a.send("POST", "/api/plugin/job/other/good/run", a.root, nil).status)

	for token, status := range map[string]int{"": 401, a.user: 403} {
		assert.Equal(t, status, a.send("GET", "/api/plugin/job", token, nil).status)
		assert.Equal(t, status, a.send("POST", jobPath("bad"), token, nil).status)
	}
	assert.Equal(t, true, a.ok("GET", "/api/config", nil).get("plugin_jobs"))
	assert.NotContains(t, a.send("GET", "/api/config", a.user, nil).body, "plugin_jobs")
	assert.NotContains(t, a.ok("GET", "/api/config", nil).body, `"plugin-job"`, "not for the permissions of roles")
}

func TestPluginJobsWithPermissionsAndKeys(t *testing.T) {
	a := newWebhookApp(t, withJobs(t, map[string]string{"good": "() => {}"})).start()
	role, err := db.Builder[*fs.Role](a.DB()).Where(db.EQ("name", "editor")).First(t.Context())
	require.NoError(t, err)
	_, err = db.Create[*fs.Permission](t.Context(), a.DB(), entity.New().
		Set("role_id", role.ID).Set("resource", "api.plugin-job.*").Set("value", "allow"))
	require.NoError(t, err)
	require.NoError(t, a.UpdateCache(t.Context()))
	key := a.ok("POST", "/api/api-key", map[string]any{"name": "key", "role_ids": []string{role.ID.String()}}).text("key")
	require.NotEmpty(t, key)
	assert.Equal(t, 200, a.send("GET", "/api/content/article", key, nil).status)
	for _, token := range []string{a.user, key} {
		assert.Equal(t, 403, a.send("GET", "/api/plugin/job", token, nil).status)
		assert.Equal(t, 403, a.send("POST", jobPath("good"), token, nil).status)
	}
	assert.Empty(t, a.job("good")["state"])
}

func TestPluginJobTableIsHidden(t *testing.T) {
	a := newWebhookApp(t, withJobs(t, map[string]string{"good": "() => {}"})).start()
	a.ok("POST", jobPath("good"), nil)
	a.waitJob("good", "success")
	for _, path := range []string{"/api/content/_plugin_job", "/api/schema/_plugin_job"} {
		assert.Contains(t, []int{400, 404}, a.send("GET", path, a.root, nil).status, path)
	}
	for _, path := range []string{"/api/config", "/api/schema", "/docs/openapi.json"} {
		assert.NotContains(t, a.ok("GET", path, nil).body, "_plugin_job", path)
	}
	activities, err := db.Builder[*fs.Activity](a.DB()).Where(db.EQ("schema_name", "_plugin_job")).Count(t.Context())
	require.NoError(t, err)
	assert.Zero(t, activities)
}

func TestWithoutPluginJobs(t *testing.T) {
	a := newWebhookApp(t, func(config *fs.Config) { config.WebhookConfig = nil })
	before := runtime.NumGoroutine()
	a.Services().Job().Start()
	assert.LessOrEqual(t, runtime.NumGoroutine(), before)
	a.start()
	assert.Equal(t, 404, a.send("GET", "/api/plugin/job", a.root, nil).status)
	assert.Equal(t, 404, a.send("POST", jobPath("good"), a.root, nil).status)
	assert.NotContains(t, a.ok("GET", "/api/config", nil).body, "plugin_jobs")
	assert.NotContains(t, a.ok("GET", "/docs/openapi.json", nil).body, "/plugin/job")
	count, err := db.Builder[*fs.PluginJob](a.DB()).Count(t.Context())
	require.NoError(t, err)
	assert.Zero(t, count)
}

// The commands create the app, but do not start it.
func TestPluginJobsRunOnlyInTheServer(t *testing.T) {
	a := newWebhookApp(t, withJobs(t, map[string]string{"good": "() => {}"}))
	assert.Equal(t, 503, a.send("POST", jobPath("good"), a.root, nil).status)
	a.start()
	a.ok("POST", jobPath("good"), nil)
	a.waitJob("good", "success")

	off := newWebhookApp(t, withJobs(t, map[string]string{"good": "() => {}"}), func(config *fs.Config) {
		config.PluginConfig.Jobs = new(bool)
	}).start()
	list := off.ok("GET", "/api/plugin/job", nil)
	assert.Equal(t, false, list.get("enabled"))
	assert.Equal(t, "good", list.text("items", 0, "name"))
	resp := off.send("POST", jobPath("good"), off.root, nil)
	assert.Equal(t, 403, resp.status)
	assert.Contains(t, resp.body, "APP_PLUGIN_JOBS")
}

func TestPluginJobAfterReload(t *testing.T) {
	a := newWebhookApp(t, withJobs(t, map[string]string{
		"add": `async context => {
			for (let i = 0; i < 1000; i++) {
				if ($db().Builder('article').Count(context) > 0) break;
				await new Promise(resolve => setTimeout(resolve, 10));
			}
			$db().Create(context, 'later', { title: 'from the job' });
		}`,
	})).start()
	a.ok("POST", jobPath("add"), nil)
	// The reload replaces the client while the job runs.
	later := strings.ReplaceAll(articleSchema, "article", "later")
	a.ok("POST", "/api/schema", utils.Must(utils.ParseHJSON[map[string]any]([]byte(later))))
	a.createArticle("one")
	a.waitJob("add", "success")
	a.ok("POST", jobPath("add"), nil)
	require.Eventually(t, func() bool { return a.ok("GET", "/api/content/later", nil).get("total") == 2.0 }, 10*time.Second, 20*time.Millisecond)
}

// stepsDuring counts how many times the test can sleep for 10 milliseconds while the
// function runs. On a busy computer, the steps also take longer.
func stepsDuring(function func()) (steps int) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		function()
	}()
	for {
		select {
		case <-done:
			return steps
		default:
			time.Sleep(10 * time.Millisecond)
			steps++
		}
	}
}

func TestShutdownWithPluginJobs(t *testing.T) {
	for name, function := range map[string]string{
		"fetch":   "async () => { await fetch(base); }",
		"promise": "() => new Promise(() => {})",
		"loop":    "() => { for (;;); }",
		"quick":   "() => new Promise(resolve => setTimeout(resolve, 300))",
	} {
		t.Run(name, func(t *testing.T) {
			file := ""
			a := newWebhookApp(t, withJobs(t, map[string]string{"run": function}), func(config *fs.Config) {
				config.ShutdownTimeout = 1
				file = filepath.Join(config.Dir, "jobs.db")
				config.DBConfig = &db.Config{Driver: "sqlite", Name: file, Logger: config.Logger}
			}).start()
			a.ok("POST", jobPath("run"), nil)
			// It waits for one second twice. The next longer waits of the app are ten times as
			// long: the default for ShutdownTimeout and the time limit of the job.
			var err error
			assert.Less(t, stepsDuring(func() { err = a.Shutdown() }), 500)
			require.NoError(t, err)
			assert.Equal(t, 503, a.send("POST", jobPath("run"), a.root, nil).status)

			other, err := fastschema.New(&fs.Config{
				Dir: tempDir(t), HideResourcesInfo: true, Logger: logger.CreateMockLogger(true),
				DBConfig: &db.Config{Driver: "sqlite", Name: file},
			})
			require.NoError(t, err)
			shutdownAfter(t, other)
			rows, err := db.Builder[*fs.PluginJob](other.DB()).Get(context.Background())
			require.NoError(t, err)
			require.Len(t, rows, 1)
			assert.Zero(t, rows[0].LeaseUntil)
			if name == "quick" {
				assert.Equal(t, "success", rows[0].State)
				return
			}
			assert.Equal(t, "failed", rows[0].State)
			assert.Contains(t, rows[0].Error, "the app was shut down")
		})
	}
}

func TestPluginJobsBeforeTheMigration(t *testing.T) {
	file := ""
	withFile := func(mode string) func(config *fs.Config) {
		return func(config *fs.Config) {
			if file == "" {
				file = filepath.Join(config.Dir, "jobs.db")
			}
			config.DBConfig = &db.Config{Driver: "sqlite", Name: file, MigrationMode: mode, Logger: config.Logger}
		}
	}
	a := newWebhookApp(t, withFile("auto"), withJobs(t, map[string]string{"good": "() => {}"}))
	_, err := a.DB().Exec(t.Context(), "DROP TABLE _plugin_job")
	require.NoError(t, err)
	a.Config().DBConfig.MigrationMode = "manual"
	a.start()
	for range 2 {
		for _, route := range [][2]string{{"GET", "/api/plugin/job"}, {"POST", jobPath("good")}} {
			resp := a.send(route[0], route[1], a.root, nil)
			assert.Equal(t, 503, resp.status, route)
			assert.Contains(t, resp.body, "DB_MIGRATION_MODE=auto")
		}
	}
	a.createArticle("the app works")
	require.NoError(t, a.Shutdown())
	assert.Len(t, a.logged("The jobs of plugins do not run. The table for jobs does not exist"), 1)
}

// A transaction that the plugin does not end would lock the database of SQLite.
func TestPluginJobWithAnOpenTransaction(t *testing.T) {
	a := newWebhookApp(t, withJobs(t, map[string]string{
		"open": "async context => { $db().Tx(context).Create(context, 'article', { title: 'lost' }); await new Promise(() => {}); }",
	}), func(config *fs.Config) {
		config.DBConfig = &db.Config{Driver: "sqlite", Name: filepath.Join(config.Dir, "jobs.db"), Logger: config.Logger}
		file := filepath.Join(config.Dir, "data", "plugins", "my jobs", "plugin.js")
		code := string(utils.Must(os.ReadFile(file)))
		require.NoError(t, os.WriteFile(file, []byte(strings.Replace(code, "run: open,", "run: open, timeout: 1,", 1)), 0o600))
	}).start()
	a.ok("POST", jobPath("open"), nil)
	assert.Equal(t, "the time limit of 1 seconds ended", a.waitJob("open", "failed")["error"])
	a.createArticle("the app works")
	assert.Equal(t, 1.0, a.ok("GET", "/api/content/article", nil).get("total"))
}
