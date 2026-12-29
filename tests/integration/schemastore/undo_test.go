package schemastore

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/utils"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withStores runs the test with both stores. MySQL and MariaDB get the same statements, and
// they need most of the time, because every change of a table waits for the disk. So each of
// them has one of the stores.
func withStores(t *testing.T, test func(t *testing.T, d *target, store string)) {
	for store, kind := range map[string]string{"files": "mariadb", "database": "mysql"} {
		servers := slices.DeleteFunc(newest(h.MysqlConfigs), func(server h.DBConfig) bool {
			return !strings.HasPrefix(server.Name, kind)
		})
		t.Run(store, func(t *testing.T) {
			onDatabases(t, servers, newest(h.PostgresConfigs), func(t *testing.T, d *target) { test(t, d, store) })
		})
	}
}

func withRelation(name string) string {
	return strings.Replace(noteJSON, `"optional": true}`, `"optional": true},
		{"type": "relation", "name": "`+name+`", "label": "Tags", "optional": true,
		 "relation": {"schema": "tag", "field": "notes", "type": "m2m", "owner": true, "optional": true}}`, 1)
}

func withField(content, field string) string {
	return strings.Replace(content, `"fields": [`, `"fields": [`+field+`,`, 1)
}

var headline = strings.ReplaceAll(noteJSON, `"title"`, `"headline"`)

func tables(names ...string) []*db.RenameItem {
	items := []*db.RenameItem{}
	for i := 0; i < len(names); i += 2 {
		items = append(items, &db.RenameItem{Type: "table", From: names[i], To: names[i+1]})
	}
	return items
}

// A table that does not exist cannot be renamed, whatever the new name is.
func TestRenameOfAMissingTable(t *testing.T) {
	t.Parallel()
	withStores(t, func(t *testing.T, d *target, store string) {
		dir := appDir(t, map[string]string{"note": noteJSON, "tag": tagJSON})
		a := d.start(t, dir, store)
		a.add("tag", "name", "go")
		a.add("role", "name", "extra")
		roles := a.values("role", "name")
		versions := a.versions()

		for _, renames := range [][]*db.RenameItem{
			tables("nope", "tags"), tables("nope", "roles"), tables("nope", "other"),
			tables("nope", "_schema_versions"), {nil},
		} {
			data := updateData(t, strings.Replace(noteJSON, `"Body"`, `"Text"`, 1))
			data.RenameTables = renames
			_, err := a.Services().Schema().Update(a.request("note"), data)
			assert.Equal(t, http.StatusBadRequest, statusOf(err), "%v", err)
		}
		assert.NoDirExists(t, dir+"/data/backup")
		assert.Equal(t, versions, a.versions())
		// Whether the new name is used can depend on the server, so only the migration refuses it.
		data := updateData(t, noteJSON)
		data.RenameTables = tables("notes", "tags")
		_, err := a.Services().Schema().Update(a.request("note"), data)
		require.ErrorContains(t, err, "tags, which exists")
		versions = a.versions()
		data = updateData(t, noteJSON)
		data.RenameFields = []*db.RenameItem{nil}
		_, err = a.Services().Schema().Update(a.request("note"), data)
		assert.Equal(t, http.StatusBadRequest, statusOf(err), "%v", err)

		assert.Equal(t, []string{"go"}, a.values("tag", "name"))
		assert.Equal(t, roles, a.values("role", "name"))
		assert.Equal(t, versions, a.versions())
		assert.Equal(t, noteJSON, string(read(t, dir, "note")))
	})
}

// undoCase is a change that fails. The content must stay where the old schemas look for it.
type undoCase struct {
	before, after string
	fields        []string // that are renamed
	tables        []*db.RenameItem
	prepare       func(a *app) error
}

var undoCases = map[string]undoCase{
	"again": { // The answer to the first request was lost.
		before: noteJSON, after: strings.ReplaceAll(headline, `"notes"`, `"memos"`), fields: []string{"title", "headline"},
		prepare: func(a *app) error { return a.update("note", headline, "title", "headline") },
	},
	"other table": {
		before: noteJSON, after: strings.ReplaceAll(headline, `"notes"`, `"memos"`), fields: []string{"title", "headline"},
		tables: tables("tags", "marks"),
	},
	"swap": {
		before: noteJSON, after: strings.ReplaceAll(noteJSON, `"notes"`, `"memos"`), fields: []string{"title", "body", "body", "title"},
	},
	"chain": {
		before: noteJSON, fields: []string{"title", "body", "body", "extra"},
		after: strings.NewReplacer(`"notes"`, `"memos"`, `"body"`, `"extra"`, `"title"`, `"body"`, `"Title"`, `"Title", "optional": true`).Replace(noteJSON),
	},
	"new field": {
		before: noteJSON, fields: []string{"title", "headline"},
		after: withField(strings.ReplaceAll(headline, `"notes"`, `"memos"`), `{"type": "string", "name": "title", "label": "New", "optional": true}`),
	},
	"removed relation": {before: withRelation("labels"), after: strings.ReplaceAll(noteJSON, `"notes"`, `"memos"`)},
	"renamed relation": {before: withRelation("labels"), after: withRelation("tags"), fields: []string{"labels", "tags"}},
}

func (c undoCase) run(a *app) error {
	data := updateData(a.t, c.after, c.fields...)
	data.RenameTables = c.tables
	_, err := a.Services().Schema().Update(a.request("note"), data)
	return err
}

// start returns an app with content.
func (c undoCase) start(t *testing.T, d *target, dir, store string, change ...func(*fs.Config)) *app {
	t.Helper()
	a := d.start(t, dir, store, change...)
	require.NoError(t, a.create(c.before))
	tag, err := db.Create[*entity.Entity](t.Context(), a.DB(), entity.New().Set("name", "go"), "tag")
	require.NoError(t, err)
	values := []any{"title", "first", "body", "text"}
	if strings.Contains(c.before, "labels") {
		values = append(values, "labels", []*entity.Entity{entity.New(tag.ID())})
	}
	a.add("note", values...)
	if c.prepare != nil {
		require.NoError(t, c.prepare(a))
	}
	return a
}

// check looks for the content of the schemas from before the change.
func (c undoCase) check(a *app, info ...any) bool {
	a.t.Helper()
	title := "title"
	if c.prepare != nil {
		title = "headline"
	}
	ok := assert.Equal(a.t, []string{"first"}, a.values("note", title), info...) &&
		assert.Equal(a.t, []string{"text"}, a.values("note", "body"), info...) &&
		assert.Equal(a.t, []string{"go"}, a.values("tag", "name"), info...)
	if strings.Contains(c.before, "labels") {
		records, err := db.Builder[*entity.Entity](a.DB(), "note").Select("title", "labels.name").Get(a.t.Context())
		require.NoError(a.t, err)
		ok = assert.Contains(a.t, encoded(a.t, records[0]), `"go"`, info...) && ok
	}
	return ok
}

// The change fails while it renames, and after that while it creates a table.
func TestUndoOfAFailedChange(t *testing.T) {
	t.Parallel()
	for name, c := range undoCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withStores(t, func(t *testing.T, d *target, store string) {
				a := c.start(t, d, appDir(t, map[string]string{"tag": tagJSON}), store)
				if strings.Contains(c.after, "memos") {
					block := d.breakMigrations(t)
					require.Error(t, c.run(a))
					c.check(a)
					block()
				}
				d.exec(t, "CREATE VIEW links AS SELECT 1 AS x")
				later := c
				later.after = withField(c.after, marksField)
				err := later.run(a)
				if store == "files" && d.config.Driver == "mysql" && slices.Contains([]string{"new field", "other table"}, name) {
					// MySQL keeps what the change has created with an old name, so the log has to help.
					require.Error(t, err)
					assert.Contains(t, a.logs(), "not known whether its renames were undone")
					return
				}
				require.ErrorContains(t, err, "links")
				c.check(a, "%v", err)
				require.NoError(t, a.create(strings.ReplaceAll(tagJSON, "tag", "other")))
			})
		})
	}
}

// The database fills a new required column of old records. That is not content.
func TestUndoOfARequiredFieldWithAnOldName(t *testing.T) {
	for name, more := range map[string]string{"empty": "", "default": `, "default": "none"`} {
		t.Run(name, func(t *testing.T) {
			onEachKind(t, func(t *testing.T, d *target) {
				a := d.start(t, appDir(t, map[string]string{"note": noteJSON, "tag": tagJSON}), "database")
				a.add("note", "title", "first")
				d.exec(t, "CREATE VIEW links AS SELECT 1 AS x")
				again := withField(withField(headline, `{"type": "string", "name": "title", "label": "New"`+more+`}`), marksField)
				require.Error(t, a.update("note", again, "title", "headline"))
				assert.Equal(t, []string{"first"}, a.values("note", "title"), a.logs())
				require.NoError(t, a.create(strings.ReplaceAll(tagJSON, "tag", "other")))
			})
		})
	}
}

// The connections end before a statement of the change. A server needs a second or more for
// each step, so the cases share the steps: every step is tested with one of them or more.
func TestUndoWithoutAConnection(t *testing.T) {
	t.Parallel()
	for i, name := range slices.Sorted(maps.Keys(undoCases)) {
		c := undoCases[name]
		t.Run(name, func(t *testing.T) {
			onEachKind(t, func(t *testing.T, d *target) {
				if d.name == "sqlite" {
					t.Skip("it has no server")
				}
				admin := d.connect(t)
				defer admin.Close()
				ended, at, stride := 0, int64(1+i%4), int64(4)
				if d.config.Driver == "mysql" { // MySQL and MariaDB get the same statements.
					stride = 8
					at += utils.If[int64](strings.HasPrefix(d.name, "mariadb"), 4, 0)
				}
				for reached := true; reached; at += stride {
					for _, table := range tablesOf(t, admin) {
						dropTable(t, admin, table)
					}
					log := &killer{MockLogger: logger.CreateMockLogger(true), at: at, act: func() { endOtherConnections(t, admin) }}
					a := c.start(t, d, appDir(t, map[string]string{"tag": tagJSON}), "database", func(config *fs.Config) {
						config.Logger, config.DBConfig.LogQueries, config.DBConfig.Logger = log, true, log
					})
					a.log = log.MockLogger
					for { // An app with a failed change can be used for the next step.
						log.at = at
						log.step.Store(0)
						log.armed.Store(true)
						err := c.run(a)
						log.armed.Store(false)
						if log.step.Load() >= at {
							ended++
						}
						if err == nil { // Only the result is stored later.
							break
						}
						require.GreaterOrEqual(t, log.step.Load(), at, "only a lost connection is a reason to fail: %v", err)
						require.True(t, c.check(a, "step %d: %v", at, err), a.logs())
						if name == "renamed relation" && admin.Dialect() == "mysql" {
							// The new keys of the junction table can be left. The next migration
							// does not know them, and they are in its way.
							break
						}
						at += stride
					}
					reached = log.step.Load() >= at
					a.stop()
				}
				assert.Positive(t, ended)
			})
		})
	}
}

func tablesOf(t *testing.T, client db.Client) []string {
	t.Helper()
	schema := map[string]string{"mysql": "DATABASE()", "postgres": "CURRENT_SCHEMA()"}[client.Dialect()]
	rows, err := client.DB().Query("SELECT table_name FROM information_schema.tables WHERE table_schema = " + schema)
	require.NoError(t, err)
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		name := ""
		require.NoError(t, rows.Scan(&name))
		names = append(names, name)
	}
	require.NoError(t, rows.Err())
	return names
}

func dropTable(t *testing.T, client db.Client, name string) {
	t.Helper()
	statements := []string{`DROP TABLE "` + name + `" CASCADE`}
	if client.Dialect() == "mysql" {
		statements = []string{"SET FOREIGN_KEY_CHECKS = 0", "DROP TABLE `" + name + "`", "SET FOREIGN_KEY_CHECKS = 1"}
	}
	conn, err := client.DB().Conn(t.Context())
	require.NoError(t, err)
	defer conn.Close()
	for _, statement := range statements {
		_, err := conn.ExecContext(t.Context(), statement)
		require.NoError(t, err)
	}
}

// A version without planned renames was interrupted before them, whatever the request was.
func TestGiveUpWithoutRenames(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON, "tag": tagJSON})
		a := d.start(t, dir, "database")
		a.add("tag", "name", "go")
		require.NoError(t, a.create(strings.ReplaceAll(tagJSON, "tag", "other")))
		a.set(2, "state", "pending")
		a.set(2, "checksum", "x")
		a.set(2, "changes", `{"rename_tables": [{"type": "table", "from": "nope", "to": "tags"}]}`)
		a.stop()
		d.expireLease(t)

		a = d.start(t, dir, "database")
		assert.Contains(t, a.logs(), "It has renamed nothing")
		assert.Equal(t, []string{"1 import applied", "2 api failed"}, a.versions())
		assert.Equal(t, []string{"go"}, a.values("tag", "name"))
	})
}
