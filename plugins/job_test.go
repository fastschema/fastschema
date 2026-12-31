package plugins_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/plugins"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newJobManager returns the plugin "test-plugin" with the function run and what the code
// adds to Config.
func newJobManager(t *testing.T, config *fs.Config, code, configCode string) (*fastschema.App, *plugins.Manager, error) {
	t.Helper()
	app, _ := newAccessPlugin(t, config, `
		`+code+`
		const helper = () => {};
		const Config = config => { `+configCode+` };
		export default { Config, run };
	`)
	manager, err := plugins.NewManager(app, app.Dir()+"/data/plugins", nil)
	require.NoError(t, err)
	return app, manager, manager.Config()
}

func TestAddJob(t *testing.T) {
	_, manager, err := newJobManager(t, &fs.Config{}, `const run = () => {};`, `
		config.AddJob({ name: 'first_Job-1', schedule: '30 2 * * *', run, timezone: 'Europe/Berlin', timeout: 3600 });
		config.AddJob({ name: 'second', schedule: '@hourly', run, timezone: undefined, timeout: undefined });
	`)
	require.NoError(t, err)
	jobs := manager.Jobs()
	require.Len(t, jobs, 2)
	assert.Equal(t, "test-plugin", jobs[0].Plugin())
	assert.Equal(t, "first_Job-1", jobs[0].Name())
	assert.Equal(t, "30 2 * * *", jobs[0].Schedule())
	assert.Equal(t, "Europe/Berlin", jobs[0].Timezone())
	assert.Equal(t, time.Hour, jobs[0].Timeout())
	start := time.Date(2026, 7, 1, 1, 0, 0, 0, time.UTC)
	assert.True(t, jobs[0].Next(start).Equal(time.Date(2026, 7, 2, 0, 30, 0, 0, time.UTC)))
	assert.Equal(t, "UTC", jobs[1].Timezone())
	assert.Equal(t, time.Minute, jobs[1].Timeout())
	assert.True(t, manager.JobsEnabled())
	assert.Equal(t, 4, manager.MaxJobs())
}

func TestAddJobErrors(t *testing.T) {
	const valid = `name: 'clean', schedule: '* * * * *', run`
	for options, message := range map[string]string{
		``:                       "AddJob needs an object",
		`null`:                   "AddJob needs an object",
		`'clean'`:                "AddJob needs an object",
		`{ schedule: '@daily' }`: "the name must be",
		`{ name: 5 }`:            "the name must be",
		`{ name: '' }`:           "the name must be",
		`{ name: 'a b' }`:        "the name must be",
		`{ name: '\u00e9' }`:     "the name must be",
		`{ name: 'a'.repeat(101), schedule: '@daily', run }`: "the name must be",
		`{ name: 'clean', run }`:                             "five fields",
		`{ name: 'clean', run, schedule: 5 }`:                "the schedule must be a string",
		`{ name: 'clean', run, schedule: '* * * * * *' }`:    "five fields",
		`{ name: 'clean', schedule: '@daily' }`:              "run is missing",
		`{ name: 'clean', schedule: '@daily', run: 'run' }`:  "not a function",
		`{ name: 'clean', schedule: '@daily', run: helper }`: "does not contain: 'helper'",
		`{ name: 'clean', schedule: '@daily', run() {}, }`:   "", // has the name of the export
		`{ ` + valid + `, timezone: 'Mars/Base' }`:           `"Mars/Base" is unknown`,
		`{ ` + valid + `, timezone: 'Local' }`:               "the timezone must be",
		`{ ` + valid + `, timezone: '' }`:                    "the timezone must be",
		`{ ` + valid + `, timezone: null }`:                  "the timezone must be",
		`{ ` + valid + `, timeout: 0 }`:                      "the timeout must be",
		`{ ` + valid + `, timeout: 3601 }`:                   "the timeout must be",
		`{ ` + valid + `, timeout: 1.5 }`:                    "the timeout must be",
		`{ ` + valid + `, timeout: NaN }`:                    "the timeout must be",
		`{ ` + valid + `, timeout: '60' }`:                   "the timeout must be",
		`{ ` + valid + `, timezon: 'UTC' }`:                  `unknown option "timezon"`,
	} {
		_, _, err := newJobManager(t, &fs.Config{}, `const run = () => {};`, `config.AddJob(`+options+`);`)
		if message == "" {
			require.NoError(t, err, options)
			continue
		}
		require.ErrorContains(t, err, message, options)
		assert.ErrorContains(t, err, "plugin test-plugin", options)
		if strings.Contains(options, "'clean'") && strings.HasPrefix(options, "{") {
			assert.ErrorContains(t, err, `job "clean"`, options)
		}
	}

	for name, code := range map[string]string{
		"twice":        `for (const _ of [1, 2]) config.AddJob({ ` + valid + ` });`,
		"in a promise": `(async () => { config.AddJob({ ` + valid + `, timeout: -1 }); })();`,
		"caught":       `try { config.AddJob({ ` + valid + `, timeout: -1 }); } catch {}`,
	} {
		_, _, err := newJobManager(t, &fs.Config{}, `const run = () => {};`, code)
		assert.ErrorContains(t, err, `plugin test-plugin: job "clean"`, name)
	}
}

func TestAddJobOnlyInConfig(t *testing.T) {
	app, _ := newAccessPlugin(t, &fs.Config{}, `
		let kept;
		const run = () => {};
		const Config = config => { kept = config; };
		const Init = () => { kept.AddJob({ name: 'late', schedule: '@daily', run }); };
		export default { Config, Init, run };
	`)
	manager, err := plugins.NewManager(app, app.Dir()+"/data/plugins", nil)
	require.NoError(t, err)
	require.NoError(t, manager.Config())
	require.ErrorContains(t, manager.Init(), "AddJob can only be used in Config")
	assert.Empty(t, manager.Jobs())
}

// newJob returns the job for the function run, with a time limit in seconds. The code can
// use base, the URL of the server.
func newJob(t *testing.T, config *fs.Config, handler http.HandlerFunc, limit int, code string) (*fastschema.App, *plugins.Job) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	if config.PluginConfig == nil {
		config.PluginConfig = &fs.PluginConfig{FetchHosts: []string{"*"}}
	}
	app, manager, err := newJobManager(t, config, `
		const base = '`+server.URL+`';
		let calls = 0;
		const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
		`+code, fmt.Sprintf(`config.AddJob({ name: 'job', schedule: '@daily', run, timeout: %d });`, limit))
	require.NoError(t, err)
	require.Len(t, manager.Jobs(), 1)
	return app, manager.Jobs()[0]
}

var scheduledAt = time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)

func TestJobRun(t *testing.T) {
	t.Setenv("PLUGIN_TEST_KEY", "hidden-value")
	log := logger.CreateMockLogger(true)
	config := &fs.Config{Logger: log, PluginTimeout: 1, PluginConfig: &fs.PluginConfig{
		FetchHosts: []string{"*"}, Secrets: []string{"PLUGIN_TEST_KEY"},
	}}
	app, job := newJob(t, config, echoHandler, 10, `
		const check = (ok, message) => { if (!ok) throw new Error(message); };
		async function run(context, job) {
			check(++calls === 1, 'variables of the last run');
			check(this.run === run, 'this');
			check(context.User() === null, 'user');
			check(job.name === 'job' && job.scheduledAt.toISOString() === '2026-01-02T03:04:00.000Z', 'job');
			check(Object.keys(job).sort().join() === 'lastSuccessAt,name,scheduledAt', Object.keys(job).join());
			const last = job.lastSuccessAt === null ? 'none' : job.lastSuccessAt.toISOString();
			const res = await fetch(base + '/' + $secret('PLUGIN_TEST_KEY'));
			check((await res.json()).path === '/hidden-value', 'fetch');
			$db().Create(context, 'role', { name: 'role ' + last });
			check($db().Builder('role').Count($context()) > 0, 'count');
			$logger().Info('last success: ' + last);
			return { ignored: () => {} };
		}
	`)
	require.NoError(t, job.Run(t.Context(), scheduledAt, time.Time{}))
	require.NoError(t, job.Run(t.Context(), scheduledAt, scheduledAt.Add(-time.Hour)))
	roles, err := db.Builder[*fs.Role](app.DB()).Get(t.Context())
	require.NoError(t, err)
	names := []string{}
	for _, role := range roles {
		names = append(names, role.Name)
	}
	assert.ElementsMatch(t, []string{"role none", "role 2026-01-02T02:04:00.000Z"}, names)
}

func TestJobErrors(t *testing.T) {
	for code, message := range map[string]string{
		`const run = () => { throw new Error('own error'); };`:                       "own error",
		`const run = async () => { await sleep(1); throw new Error('own error'); };`: "own error",
		`const run = () => { null.x; };`:                                             "cannot read property",
		`const run = () => Promise.reject('text');`:                                  "text",
		`const run = ctx => { $db().Create(ctx, 'unknown', {}); };`:                  "unknown",
		`const run = async () => { await fetch('http://host.invalid'); };`:           "host.invalid",
	} {
		t.Run(message, func(t *testing.T) {
			_, job := newJob(t, &fs.Config{}, echoHandler, 10, code)
			require.ErrorContains(t, job.Run(t.Context(), scheduledAt, time.Time{}), message)
		})
	}
}

// blockedJobs do not end on their own.
var blockedJobs = map[string]string{
	"fetch":        `const run = async () => { await fetch(base); };`,
	"fetch, again": `const run = async () => { for (;;) try { await fetch(base); } catch { await sleep(10); } };`,
	"promise":      `const run = () => new Promise(() => {});`,
	"timer":        `const run = () => sleep(60_000);`,
	"loop":         `const run = () => { for (;;); };`,
	"await loop":   `const run = async () => { for (;;) await null; };`,
	"loop later":   `const run = async () => { await sleep(100); for (;;) try { for (;;); } catch {} };`,
	"transaction": `const run = async ctx => {
		const tx = $db().Tx(ctx);
		tx.Create(ctx, 'role', { name: 'of the transaction' });
		await sleep(60_000);
	};`,
}

func TestJobTimeLimit(t *testing.T) {
	for name, code := range blockedJobs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, job := newJob(t, &fs.Config{}, slowHandler, 1, code)
			start := time.Now()
			err := job.Run(t.Context(), scheduledAt, time.Time{})
			require.ErrorContains(t, err, "the time limit of 1 seconds ended")
			assert.GreaterOrEqual(t, time.Since(start), time.Second)
			assert.Less(t, time.Since(start), 6*time.Second)

			// The database can be used and has nothing of the transaction.
			count, err := db.Builder[*fs.Role](app.DB()).Count(t.Context())
			require.NoError(t, err)
			assert.Zero(t, count)
		})
	}
}

func TestJobIsCanceled(t *testing.T) {
	reason := errors.New("the reason")
	for name, code := range blockedJobs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, job := newJob(t, &fs.Config{}, slowHandler, 5, code)
			ctx, cancel := context.WithCancelCause(t.Context())
			start := time.Now()
			time.AfterFunc(500*time.Millisecond, func() { cancel(reason) })
			require.ErrorIs(t, job.Run(ctx, scheduledAt, time.Time{}), reason)
			assert.Less(t, time.Since(start), 4*time.Second)
		})
	}
}

// A job has its own runtime and its own time limit.
func TestJobAndPluginTimeout(t *testing.T) {
	t.Parallel()
	_, job := newJob(t, &fs.Config{PluginTimeout: 1}, echoHandler, 10, `const run = () => sleep(1500);`)
	assert.NoError(t, job.Run(t.Context(), scheduledAt, time.Time{}))
}

func TestJobWithoutAwait(t *testing.T) {
	t.Parallel()
	log := logger.CreateMockLogger(true)
	_, job := newJob(t, &fs.Config{Logger: log}, slowHandler, 10, `const run = () => { fetch(base); };`)
	start := time.Now()
	require.NoError(t, job.Run(t.Context(), scheduledAt, time.Time{}))
	assert.Less(t, time.Since(start), 5*time.Second)
	assert.Contains(t, log.Last().String(), "run ended before its requests")
}

// A run that has ended cannot send anything, also if its function goes on.
func TestJobMailAfterTheEnd(t *testing.T) {
	t.Parallel()
	config := mailConfig("127.0.0.1", 1)
	config.PluginConfig = &fs.PluginConfig{Mail: true}
	app, _ := newAccessPlugin(t, config, `
		const run = () => {
			for (;;) try { $mailer().Send({ to: 'a@site.local', subject: 's', body: 'b' }); } catch {}
		};
		const Config = config => { config.AddJob({ name: 'job', schedule: '@daily', run, timeout: 3 }); };
		export default { Config, run };
	`)
	mails := &countingMailApp{App: app}
	manager, err := plugins.NewManager(mails, app.Dir()+"/data/plugins", nil)
	require.NoError(t, err)
	require.NoError(t, manager.Config())

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for mails.count.Load() == 0 && ctx.Err() == nil {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	require.ErrorIs(t, manager.Jobs()[0].Run(ctx, scheduledAt, time.Time{}), context.Canceled)
	sent := mails.count.Load()
	assert.NotZero(t, sent)
	time.Sleep(300 * time.Millisecond)
	assert.Equal(t, sent, mails.count.Load())
}

// Run returns at the time limit in any case. The loop itself has to end, too, or it would
// use a processor for ever.
func TestJobLoopEndsAtTheTimeLimit(t *testing.T) {
	t.Parallel()
	app, _ := newAccessPlugin(t, &fs.Config{}, `
		const run = () => {
			for (;;) {
				$logger().Info('still here');
				for (const end = Date.now() + 5; Date.now() < end;);
			}
		};
		const Config = config => { config.AddJob({ name: 'job', schedule: '@daily', run, timeout: 1 }); };
		export default { Config, run };
	`)
	log := &countingLogger{Logger: app.Logger()}
	manager, err := plugins.NewManager(&countingLogApp{app, log}, app.Dir()+"/data/plugins", nil)
	require.NoError(t, err)
	require.NoError(t, manager.Config())
	require.ErrorContains(t, manager.Jobs()[0].Run(t.Context(), scheduledAt, time.Time{}), "the time limit of 1 seconds ended")
	require.NotZero(t, log.count.Load())
	assert.Eventually(t, func() bool {
		count := log.count.Load()
		time.Sleep(300 * time.Millisecond)
		return count == log.count.Load()
	}, 10*time.Second, time.Millisecond, "the loop goes on")
}

type countingLogApp struct {
	*fastschema.App

	log logger.Logger
}

func (a *countingLogApp) Logger() logger.Logger { return a.log }

type countingLogger struct {
	logger.Logger

	count atomic.Int64
}

func (l *countingLogger) Info(...any) { l.count.Add(1) }

type countingMailApp struct {
	*fastschema.App

	count atomic.Int64
}

func (a *countingMailApp) Mailer(...string) fs.Mailer { return &countingMailer{count: &a.count} }

type countingMailer struct {
	fs.Mailer

	count *atomic.Int64
}

func (m *countingMailer) Send(*fs.Mail, ...mail.Address) error {
	m.count.Add(1)
	return nil
}
