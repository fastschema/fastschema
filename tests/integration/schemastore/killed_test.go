package schemastore

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	u "github.com/fastschema/fastschema/pkg/utils"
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
	// The tests limit themselves, see onDatabases.
	flag.Parse()
	if err := flag.Set("test.parallel", "1000"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

type processInput struct {
	Config map[string]string
	Dir    string
	Schema string   // the new content of the schema "note", or empty to only start the app
	Fields []string // that are renamed, the old and the new name of each
	Step   int64    // the statement that is not executed anymore
}

const (
	exitDone   = 0
	exitKilled = 77
)

var writes = regexp.MustCompile(`(?i)query=\s*(CREATE|ALTER|INSERT|UPDATE|DELETE|DROP|RENAME)|committed|Commit`)

// killer does something before a statement is executed.
type killer struct {
	*logger.MockLogger

	armed atomic.Bool
	step  atomic.Int64
	at    int64
	act   func()
}

func (k *killer) WithContext(logger.LogContext, ...int) logger.Logger { return k }

func (k *killer) Info(args ...any)  { k.count(args) }
func (k *killer) Debug(args ...any) { k.count(args) }

func (k *killer) count(args []any) {
	if k.armed.Load() && writes.MatchString(fmt.Sprint(args...)) && k.step.Add(1) == k.at {
		k.act()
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
	// Like after a power failure, nothing is completed or closed.
	log := &killer{MockLogger: logger.CreateMockLogger(true), at: input.Step, act: func() { os.Exit(exitKilled) }}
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
			require.NoError(t, a.update("note", input.Schema, input.Fields...))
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
	onEachKind(t, func(t *testing.T, d *target) {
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
				Dir: dir, Schema: variants()[next], Fields: []string{fields[now], fields[next]}, Step: step,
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

// Fields that get the name of another field. The names cannot show whether an exchange was
// done, so then the app has to say it.
func TestKilledDuringAChain(t *testing.T) {
	for name, fields := range map[string][2][]string{ // the changes there and back
		"chain": {{"title", "body", "body", "extra"}, {"body", "title", "extra", "body"}},
		"swap":  {{"title", "body", "body", "title"}, {"title", "body", "body", "title"}},
	} {
		t.Run(name, func(t *testing.T) {
			onEachKind(t, func(t *testing.T, d *target) {
				content := func(first, second string) string {
					return `{"name": "note", "namespace": "notes", "label_field": "id", "fields": [
						{"type": "string", "name": "` + first + `", "label": "First", "optional": true},
						{"type": "string", "name": "` + second + `", "label": "Second", "optional": true}]}`
				}
				dir := appDir(t, map[string]string{"note": content("title", "body")})
				a := d.start(t, dir, "database")
				a.add("note", "title", "first", "body", "second")
				a.stop()

				names, way, interrupted, unclear := []string{"title", "body"}, 0, 0, 0
				for step := int64(1); ; step++ {
					next := slices.Clone(names)
					for i := range fields[way] {
						if at := slices.Index(names, fields[way][i]); i%2 == 0 {
							next[at] = fields[way][i+1]
						}
					}
					killed := d.runUntil(t, processInput{Dir: dir, Schema: content(next[0], next[1]), Fields: fields[way], Step: step})
					if last := d.status(t, dir, "database").Last; last != nil && last.State == "pending" {
						interrupted++
						d.expireLease(t)
					}
					a := d.start(t, dir, "database")
					s, err := a.SchemaBuilder().Schema("note")
					require.NoError(t, err)
					if s.Field(next[0]) != nil && s.Field(next[0]).Label == "First" {
						names, way = next, 1-way
					}
					if strings.Contains(a.logs(), "it is not clear whether they were done") {
						unclear++
						if a.values("note", names[0])[0] == "second" {
							slices.Reverse(names)
						}
					}
					assert.Equal(t, []string{"first"}, a.values("note", names[0]), "step %d: %s", step, a.logs())
					assert.Equal(t, []string{"second"}, a.values("note", names[1]), "step %d", step)
					assert.ElementsMatch(t, append([]string{"id", "created_at", "updated_at", "deleted_at"}, names...), a.columns("notes"))
					// What is not clear is given up.
					assert.Equal(t, unclear > 0, strings.Contains(strings.Join(a.versions(), " "), "failed"), "step %d: %s", step, a.logs())
					a.stop()
					if !killed || t.Failed() {
						t.Logf("%d steps, %d interrupted, %d not clear", step-1, interrupted, unclear)
						break
					}
				}
				assert.Positive(t, interrupted)
				assert.Equal(t, name == "swap", unclear > 0)
				assert.Less(t, unclear, interrupted, "the stored steps show the most")
			})
		})
	}
}

// The version has to say that the field was removed, because a restart completes the change.
func TestKilledDuringTheRemovalOfAField(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		before, after := textFields("note", "a", "b"+required), textFields("note", "b")
		dir := appDir(t, map[string]string{"note": before})
		a, completed := d.start(t, dir, "database"), 0
		for step := int64(1); ; step++ {
			a.add("note", "title", "first", "a", "a", "b", "b")
			a.stop()
			killed := d.runUntil(t, processInput{Dir: dir, Schema: after, Fields: []string{"a", "b"}, Step: step})
			if last := d.status(t, dir, "database").Last; last != nil && last.State == "pending" {
				completed++
				d.expireLease(t)
			}
			a = d.start(t, dir, "database")
			if u.Must(a.SchemaBuilder().Schema("note")).HasField("a") {
				require.Equal(t, "a=a b=b", a.content("notes"), "step %d", step)
			} else {
				require.Equal(t, "b=a b_old_1=b", a.content("notes"), "step %d: %s", step, a.logs())
				require.NoError(t, a.tryToAdd("note", "second"), "step %d", step)
			}
			if !killed {
				break
			}
			_, err := a.Services().Schema().Delete(a.request("note"), nil)
			require.NoError(t, err)
			d.exec(t, "DROP TABLE notes")
			require.NoError(t, a.create(before))
		}
		assert.Positive(t, completed)
	})
}

// Relations have a table of their own, which is renamed with the field and set aside when
// the field is removed.
func TestKilledDuringAChangeOfARelation(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		withRelation := func(name string) string {
			return strings.Replace(noteJSON, `"optional": true}`, `"optional": true},
				{"type": "relation", "name": "`+name+`", "label": "Tags", "optional": true,
				 "relation": {"schema": "tag", "field": "notes", "type": "m2m", "owner": true, "optional": true}}`, 1)
		}
		dir := appDir(t, map[string]string{"tag": tagJSON})
		a := d.start(t, dir, "database")
		require.NoError(t, a.create(withRelation("tags")))
		tag, err := db.Create[*entity.Entity](t.Context(), a.DB(), entity.New().Set("name", "go"), "tag")
		require.NoError(t, err)
		a.add("note", "title", "first", "tags", []*entity.Entity{entity.New(tag.ID())})
		a.stop()

		fields := [2]string{"tags", "labels"}
		now, interrupted := 0, 0
		stride := int64(1)
		if d.name != "sqlite" {
			stride = 4
		}
		change := func(input processInput) (killed bool) {
			killed = d.runUntil(t, input)
			if last := d.status(t, dir, "database").Last; last != nil && last.State == "pending" {
				interrupted++
				d.expireLease(t)
			}
			return killed
		}
		for step := int64(1); ; step += stride {
			next := 1 - now
			killed := change(processInput{Dir: dir, Schema: withRelation(fields[next]), Fields: []string{fields[now], fields[next]}, Step: step})
			a := d.start(t, dir, "database")
			note, err := a.SchemaBuilder().Schema("note")
			require.NoError(t, err)
			require.True(t, note.HasField(fields[next]), "step %d", step)
			now = next
			records, err := db.Builder[*entity.Entity](a.DB(), "note").Select("title", fields[now]+".name").Get(t.Context())
			require.NoError(t, err)
			require.Len(t, records, 1)
			assert.Contains(t, encoded(t, records[0]), `"go"`, "step %d", step)
			assert.NotContains(t, strings.Join(a.versions(), " "), "failed", a.logs())
			a.stop()
			if !killed || t.Failed() {
				break
			}
		}
		assert.Positive(t, interrupted)

		for step := int64(1); ; step += stride {
			killed := change(processInput{Dir: dir, Schema: noteJSON, Step: step})
			a := d.start(t, dir, "database")
			note, err := a.SchemaBuilder().Schema("note")
			require.NoError(t, err)
			assert.False(t, note.HasField(fields[now]), "step %d", step)
			assert.NotContains(t, strings.Join(a.versions(), " "), "failed", "step %d: %s", step, a.logs())

			// The new relation has no links, the old ones are kept in the other table.
			require.NoError(t, a.update("note", withRelation(fields[now])))
			records, err := db.Builder[*entity.Entity](a.DB(), "note").Select("title", fields[now]+".name").Get(t.Context())
			require.NoError(t, err)
			assert.NotContains(t, encoded(t, records[0]), `"go"`, "step %d", step)
			a.stop()
			if !killed || t.Failed() {
				break
			}
		}
	})
}

func (d *target) expireLease(t *testing.T) {
	t.Helper()
	d.exec(t, "UPDATE _schema_versions SET lease_until = 1 WHERE state = 'pending'")
}

// The first start creates all tables, so only some steps are tried.
func TestKilledDuringTheFirstStart(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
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
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, "database")
		a.add("note", "title", "first")
		require.NoError(t, a.update("note", variants()[1], "title", "headline"))
		a.set(2, "state", "pending")
		a.stop()
		write(t, dir, "note", noteJSON)

		d.expireLease(t)
		a = d.start(t, dir, "database")
		assert.NotContains(t, a.logs(), "waiting")
		assert.Equal(t, []string{"first"}, a.values("note", "headline"))
		assert.Equal(t, []string{"1 import applied", "2 api applied"}, a.versions())
		assert.JSONEq(t, variants()[1], string(read(t, dir, "note")))
		assert.NotContains(t, a.logs(), "differ", "the files are the ones from before the change")
	})
}
