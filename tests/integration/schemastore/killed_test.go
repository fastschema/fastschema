package schemastore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const processEnv = "SCHEMA_STORE_TEST_PROCESS"

// TestMain is also the process that is killed.
func TestMain(m *testing.M) {
	for _, name := range []string{"MAIL", "AUTH", "STORAGE", "APP_DIR", "DB_DRIVER", "DB_MIGRATION_MODE", "SCHEMA_STORE", "SCHEMA_KEEP_VERSIONS"} {
		_ = os.Unsetenv(name)
	}
	if input := os.Getenv(processEnv); input != "" {
		testing.Init()
		os.Exit(runProcess(input))
	}
	os.Exit(m.Run())
}

type processInput struct {
	Config map[string]string
	Dir    string
	Schema string // the new content of the schema "note", or empty to only start the app
	From   string // the field that is renamed
	To     string
	Step   int64 // the statement that is not executed anymore
}

const (
	exitDone   = 0
	exitKilled = 77
)

var writes = regexp.MustCompile(`(?i)query=\s*(CREATE|ALTER|INSERT|UPDATE|DELETE|DROP|RENAME)|committed|Commit`)

// killer ends the process like a power failure: nothing is completed or closed.
type killer struct {
	*logger.MockLogger

	armed atomic.Bool
	step  atomic.Int64
	at    int64
}

func (k *killer) WithContext(logger.LogContext, ...int) logger.Logger { return k }

func (k *killer) Info(args ...any)  { k.count(args) }
func (k *killer) Debug(args ...any) { k.count(args) }

func (k *killer) count(args []any) {
	if k.armed.Load() && writes.MatchString(fmt.Sprint(args...)) && k.step.Add(1) == k.at {
		os.Exit(exitKilled)
	}
}

func runProcess(text string) int {
	input := processInput{}
	if err := json.Unmarshal([]byte(text), &input); err != nil {
		panic(err)
	}
	c := input.Config
	d := &target{config: db.Config{
		Driver: c["driver"], Name: c["name"], User: c["user"], Pass: c["pass"], Host: c["host"], Port: c["port"],
	}}
	log := &killer{MockLogger: logger.CreateMockLogger(true), at: input.Step}
	log.armed.Store(input.Schema == "")
	code := exitDone
	// The helpers need a test.
	testing.Main(func(string, string) (bool, error) { return true, nil }, []testing.InternalTest{{Name: "process", F: func(t *testing.T) {
		a, err := d.open(t, input.Dir, "database", func(config *fs.Config) {
			config.Logger, config.DBConfig.LogQueries, config.DBConfig.Logger = log, true, log
		})
		require.NoError(t, err)
		if input.Schema != "" {
			a.log = log.MockLogger
			log.armed.Store(true)
			require.NoError(t, a.update("note", input.Schema, input.From, input.To))
			log.armed.Store(false)
		}
	}}}, nil, nil)
	return code
}

// runUntil runs a process that is killed before the step. It returns false if there are
// not so many steps.
func (d *target) runUntil(t *testing.T, input processInput) bool {
	t.Helper()
	c := d.config
	input.Config = map[string]string{
		"driver": c.Driver, "name": c.Name, "user": c.User, "pass": c.Pass, "host": c.Host, "port": c.Port,
	}
	text, err := json.Marshal(input)
	require.NoError(t, err)
	process := exec.CommandContext(t.Context(), os.Args[0])
	process.Env = append(os.Environ(), processEnv+"="+string(text))
	output, err := process.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == exitKilled {
		return true
	}
	require.NoError(t, err, "step %d: %s", input.Step, tail(string(output)))
	return false
}

func tail(text string) string { return text[max(0, len(text)-3000):] }

// Every change is one of these two. The table, a column and a field without data change.
func variants() [2]string {
	return [2]string{noteJSON, strings.NewReplacer(
		`"title"`, `"headline"`, `"notes"`, `"memos"`, `"name": "body"`, `"name": "text"`,
	).Replace(noteJSON)}
}

func TestKilledDuringAChange(t *testing.T) {
	onAllDatabases(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, "database")
		a.add("note", "title", "first", "body", "x")
		a.stop()

		fields := [2]string{"title", "headline"}
		now := 0 // the variant
		interrupted := 0
		stride := int64(1)
		if d.name != "sqlite" {
			stride = 3 // A start with a server takes much longer.
		}
		for step := int64(1); ; step += stride {
			next := 1 - now
			killed := d.runUntil(t, processInput{
				Dir: dir, Schema: variants()[next], From: fields[now], To: fields[next], Step: step,
			})
			status := d.status(t, dir, "database")
			if killed && status.Last != nil && status.Last.State == "pending" {
				interrupted++
				assert.False(t, status.IsOK())
				if step > 1 || d.name != "sqlite" {
					d.expireLease(t) // Once, the start has to wait for it.
				}
			}

			a := d.start(t, dir, "database")
			// A change that was not stored did not begin.
			if s, err := a.SchemaBuilder().Schema("note"); assert.NoError(t, err) && s.HasField(fields[next]) {
				now = next
			} else {
				assert.Zero(t, interrupted, "a stored change is completed")
			}
			assert.Equal(t, []string{"first"}, a.values("note", fields[now]), "step %d", step)
			assert.NotContains(t, strings.Join(a.versions(), " "), "failed", "step %d: %s", step, a.logs())
			assert.NotContains(t, strings.Join(a.versions(), " "), "pending")
			assert.JSONEq(t, variants()[now], string(read(t, dir, "note")))
			assert.NotContains(t, a.logs(), "differ", "no file was changed by hand")
			a.stop()
			assert.True(t, d.status(t, dir, "database").IsOK())
			if !killed || t.Failed() {
				t.Logf("%d steps, %d interrupted", step-1, interrupted)
				break
			}
		}
		assert.Positive(t, interrupted)
	})
}

func (d *target) expireLease(t *testing.T) {
	t.Helper()
	d.exec(t, "UPDATE _schema_versions SET lease_until = 1 WHERE state = 'pending'")
}

// The first start creates all tables, so only some steps are tried.
func TestKilledDuringTheFirstStart(t *testing.T) {
	onAllDatabases(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		tries := 0
		for step := int64(1); d.runUntil(t, processInput{Dir: dir, Step: step}); step += 5 {
			tries++
		}
		assert.Greater(t, tries, 2)
		a := d.start(t, dir, "database")
		a.add("note", "title", "first")
		assert.Equal(t, []string{"1 import applied"}, a.versions())
		assert.True(t, d.status(t, dir, "database").IsOK())
	})
}

// The last gap: the tables are changed, but the version is not marked.
func TestKilledBeforeTheResult(t *testing.T) {
	onAllDatabases(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, "database")
		a.add("note", "title", "first")
		require.NoError(t, a.update("note", variants()[1], "title", "headline"))
		a.set(2, "state", "pending")
		a.stop()
		write(t, dir, "note", noteJSON)

		begin := time.Now()
		d.expireLease(t)
		a = d.start(t, dir, "database")
		assert.Less(t, time.Since(begin), 14*time.Second)
		assert.Equal(t, []string{"first"}, a.values("note", "headline"))
		assert.Equal(t, []string{"1 import applied", "2 api applied"}, a.versions())
		assert.JSONEq(t, variants()[1], string(read(t, dir, "note")))
		assert.NotContains(t, a.logs(), "differ", "the files are the ones from before the change")
	})
}
