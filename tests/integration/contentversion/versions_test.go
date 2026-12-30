package contentversion

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var both = map[string]string{"note": noteSchema, "tag": tagSchema}

func TestHistory(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		withoutVersions := map[string]string{"note": strings.Replace(noteSchema, `"versions": {"keep": 5}, `, "", 1), "tag": tagSchema}
		dir := appDir(t, withoutVersions)
		a := d.start(t, dir)
		one, two := a.create("tag", map[string]any{"name": "one"}), a.create("tag", map[string]any{"name": "two"})
		id := a.create("note", map[string]any{"title": "a", "views": 1, "tags": []map[string]any{{"id": one}}})
		path := "/api/content/note/" + id
		a.ok("PUT", path, map[string]any{"views": 2})
		assert.Empty(t, a.versions("notes", id), "the schema has no versions yet")
		require.NoError(t, a.Shutdown())
		require.NoError(t, u.WriteFile(dir+"/data/schemas/note.json", noteSchema))
		a = d.start(t, dir)

		// The first change stores the state from before, with its relations.
		a.ok("PUT", path, map[string]any{"title": "a"})
		assert.Empty(t, a.versions("notes", id), "nothing has changed")
		a.ok("PUT", path, map[string]any{"tags": []map[string]any{{"id": two}}})
		assert.Equal(t, "1 baseline, 2 update", a.versions("notes", id))
		first := a.ok("GET", path+"/versions/1", nil)
		assert.Equal(t, map[string]any{"title": "a", "body": nil, "views": 2.0, "tags": []any{one}}, first["data"])
		assert.Equal(t, "system", first["actor_type"])

		assert.Equal(t, []any{"tags"}, a.ok("POST", path+"/versions/1/restore", nil)["restored"])
		assert.Equal(t, "1 baseline, 2 update, 3 restore", a.versions("notes", id))
		for i := range 4 {
			a.ok("PUT", path, map[string]any{"views": 10 + i})
		}
		assert.Equal(t, "3 restore, 4 update, 5 update, 6 update, 7 update", a.versions("notes", id))

		// Many records in one update, of which one has the values already.
		ids := []string{id}
		for i := range 3 {
			ids = append(ids, a.create("note", map[string]any{"title": "a", "views": i}))
		}
		status, answer := a.send("PUT", `/api/content/note/update?filter={"title":"a"}`, map[string]any{"views": 2})
		require.Equal(t, 200, status, answer)
		assert.Equal(t, "4 update, 5 update, 6 update, 7 update, 8 update", a.versions("notes", ids[0]))
		assert.Equal(t, "1 create, 2 update", a.versions("notes", ids[1]))
		assert.Equal(t, "1 create", a.versions("notes", ids[3]))

		a.ok("DELETE", "/api/content/note/"+ids[1], nil)
		assert.Empty(t, a.versions("notes", ids[1]))
	})
}

// Two processes change the same record at the same time.
func TestTwoProcesses(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		dir := appDir(t, both)
		processes := []*instance{d.start(t, dir), d.start(t, dir)}
		a := processes[0]
		id := a.create("note", map[string]any{"title": "a", "views": 0})
		path := "/api/content/note/" + id

		for round := range 5 {
			before := int(a.ok("GET", path+"/versions?limit=1", nil)["items"].([]any)[0].(map[string]any)["number"].(float64))
			statuses := make([]int, 6)
			var wait sync.WaitGroup
			for i := range statuses {
				wait.Go(func() {
					statuses[i], _ = processes[i%2].send("PUT", fmt.Sprintf("%s?base_version=%d", path, before),
						map[string]any{"title": fmt.Sprintf("%d-%d", round, i)})
				})
			}
			wait.Wait()
			assert.Len(t, u.Filter(statuses, func(s int) bool { return s == 200 }), 1, "%v", statuses)
			assert.Len(t, u.Filter(statuses, func(s int) bool { return s == 409 }), 5, "%v", statuses)
		}

		// Without a base, every one of them is saved.
		failed := make(chan string, 20)
		var wait sync.WaitGroup
		for i := range 20 {
			wait.Go(func() {
				if status, answer := processes[i%2].send("PUT", path, map[string]any{"views": i + 1}); status != 200 {
					failed <- fmt.Sprint(status, answer)
				}
			})
		}
		wait.Wait()
		close(failed)
		for message := range failed {
			t.Error(message)
		}
		assert.Equal(t, "22 update, 23 update, 24 update, 25 update, 26 update", a.versions("notes", id))
	})
}

// A renamed table and a renamed schema keep the history, also if the change fails.
func TestRenames(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		for _, store := range []string{"files", "database"} {
			t.Run(store, func(t *testing.T) {
				if store == "database" && d.config.Driver == "sqlite" {
					d = &target{d.name, db.Config{Driver: "sqlite", Name: t.TempDir() + "/versions.db"}}
				} else if store == "database" {
					server := d.config
					server.Name = map[string]string{"mysql": "mysql", "pgx": "postgres"}[server.Driver]
					d = &target{d.name, newDatabase(t, server, "")}
				}
				a := d.start(t, appDir(t, both), func(c *fs.Config) { c.SchemaConfig = &fs.SchemaConfig{Store: store} })
				id := a.create("note", map[string]any{"title": "a", "body": "x"})
				a.ok("PUT", "/api/content/note/"+id, map[string]any{"title": "b"})
				a.exec("INSERT INTO _content_versions (id, table_name, record_id, number, action, draft, restored_from, actor_type, data, not_stored, same_data, size, hash, created_at)" +
					" VALUES ('0190a000-0000-7000-8000-000000000001', 'memos', 'former', 1, 'create', false, 0, 'system', '{}', '', false, 2, '', '2026-01-02 03:04:05')")

				current := a.ok("GET", "/api/schema/note", nil)
				renamed := func(change func(data map[string]any)) map[string]any {
					data := map[string]any{}
					for key, value := range current {
						data[key] = value
					}
					change(data)
					return data
				}

				// A unique index cannot be created, so the names go back.
				a.create("note", map[string]any{"title": "same"})
				a.create("note", map[string]any{"title": "same"})
				status, _ := a.send("PUT", "/api/schema/note", map[string]any{"schema": renamed(func(data map[string]any) {
					data["namespace"] = "memos"
					data["db"] = map[string]any{"indexes": []any{map[string]any{"name": "one_title", "unique": true, "columns": []any{"title"}}}}
				})})
				require.Equal(t, 500, status)
				assert.Equal(t, "1 create, 2 update", a.versions("notes", id))
				a.ok("PUT", "/api/content/note/"+id, map[string]any{"title": "c"})

				a.ok("PUT", "/api/schema/note", map[string]any{"schema": renamed(func(data map[string]any) {
					data["name"], data["namespace"] = "memo", "memos"
				})})
				assert.Empty(t, a.versions("notes", id))
				assert.Equal(t, "1 create, 2 update, 3 update", a.versions("memos", id))
				assert.Empty(t, a.versions("memos", "former"), "it belongs to another table")
				a.ok("PUT", "/api/content/memo/"+id, map[string]any{"title": "d"})
				assert.Equal(t, "1 create, 2 update, 3 update, 4 update", a.versions("memos", id))
				assert.Equal(t, []any{"title"}, a.ok("POST", "/api/content/memo/"+id+"/versions/1/restore", nil)["restored"])
			})
		}
	})
}

func TestCleanup(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, both), func(c *fs.Config) { c.ContentConfig = &fs.ContentConfig{VersionsMaxAge: 10} })
		id, orphan := a.create("note", map[string]any{"title": "a"}), a.create("note", map[string]any{"title": "x"})
		a.ok("PUT", "/api/content/note/"+id, map[string]any{"title": "b"})
		a.ok("PUT", "/api/content/note/"+id, map[string]any{"title": "c"})
		a.exec("INSERT INTO _content_versions (id, table_name, record_id, number, action, draft, restored_from, actor_type, data, not_stored, same_data, size, hash, created_at)" +
			" VALUES ('0190a000-0000-7000-8000-000000000001', 'gone', 'r', 1, 'create', false, 0, 'system', '{}', '', false, 2, '', '" +
			time.Now().UTC().Format("2006-01-02 15:04:05") + "')")
		a.exec("DELETE FROM notes WHERE title = 'x'")
		versions := a.Services().Version()

		require.NoError(t, versions.Cleanup(t.Context(), time.Now()))
		assert.Equal(t, "1 create, 2 update, 3 update", a.versions("notes", id))
		assert.Empty(t, a.versions("notes", orphan))
		assert.Equal(t, "1 create", a.versions("gone", "r"))

		require.NoError(t, versions.Cleanup(t.Context(), time.Now().AddDate(0, 0, 11)))
		assert.Equal(t, "3 update", a.versions("notes", id))
		assert.Empty(t, a.versions("gone", "r"))
	})
}

// If a rename of a table is interrupted, its content can be under another name, next to a new table
// without records. Then the history must still be there when the table gets its name back.
func TestCleanupOfAnEmptyTable(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		dir := appDir(t, both)
		limit := func(c *fs.Config) { c.ContentConfig = &fs.ContentConfig{VersionsMaxAge: 10} }
		a := d.start(t, dir, limit)
		id := a.create("note", map[string]any{"title": "a"})
		a.ok("PUT", "/api/content/note/"+id, map[string]any{"title": "b"})
		a.exec("ALTER TABLE notes RENAME TO memos")
		require.NoError(t, a.Shutdown())

		a = d.start(t, dir, limit)
		require.NoError(t, a.Services().Version().Cleanup(t.Context(), time.Now()))
		assert.Equal(t, "1 create, 2 update", a.versions("notes", id))
		a.exec("ALTER TABLE notes RENAME TO notes_empty")
		a.exec("ALTER TABLE memos RENAME TO notes")
		assert.Equal(t, "a", a.versionData("/api/content/note/"+id, 1)["title"])

		// A record that was deleted softly is one too.
		a.exec("UPDATE notes SET deleted_at = '2026-01-02 03:04:05'")
		require.NoError(t, a.Services().Version().Cleanup(t.Context(), time.Now().AddDate(0, 0, 11)))
		assert.Equal(t, "2 update", a.versions("notes", id))

		a.exec("DELETE FROM notes")
		require.NoError(t, a.Services().Version().Cleanup(t.Context(), time.Now()))
		assert.Equal(t, "2 update", a.versions("notes", id))
		require.NoError(t, a.Services().Version().Cleanup(t.Context(), time.Now().AddDate(0, 0, 11)))
		assert.Empty(t, a.versions("notes", id), "too old")
	})
}

func TestAdmin(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, both))
		id := a.create("note", map[string]any{"title": "a", "body": "secret-text"})
		path := "/api/content/note/" + id
		for i := range 4 {
			a.ok("PUT", path, map[string]any{"views": i})
		}
		versions := a.Services().Version()
		redacted, err := versions.Redact(t.Context(), "note", "body")
		require.NoError(t, err)
		assert.Equal(t, 5, redacted.Changed)
		assert.True(t, redacted.Stored)
		assert.NotContains(t, a.ok("GET", path+"/versions/2", nil)["data"], "body")
		_, err = versions.Redact(t.Context(), "nope", "body")
		require.Error(t, err)

		count, err := versions.Purge(t.Context(), "note")
		require.NoError(t, err)
		assert.Equal(t, 5, count)
		assert.Empty(t, a.versions("notes", id))
		a.ok("PUT", path, map[string]any{"views": 9})
		assert.Equal(t, "1 baseline, 2 update", a.versions("notes", id))
	})
}

// The app was updated, but its migration was not applied yet.
func TestManualMigration(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		dir := appDir(t, both)
		a := d.start(t, dir)
		tag, id := a.create("tag", map[string]any{"name": "one"}), a.create("note", map[string]any{"title": "a"})
		a.exec("DROP TABLE _content_versions")
		require.NoError(t, a.Shutdown())

		d.config.MigrationMode = "manual"
		a = d.start(t, dir)
		a.ok("PUT", "/api/content/tag/"+tag, map[string]any{"name": "two"})
		assert.Equal(t, "a", a.ok("GET", "/api/content/note/"+id, nil)["title"])
		for _, request := range [][2]string{
			{"PUT", "/api/content/note/" + id}, {"POST", "/api/content/note"}, {"DELETE", "/api/content/note/" + id},
			{"PUT", "/api/content/note/update"}, {"DELETE", "/api/content/note/delete"}, {"GET", "/api/content/note/" + id + "/versions"},
		} {
			status, answer := a.send(request[0], request[1], map[string]any{"title": "b"})
			assert.Equal(t, 503, status, "%v: %v", request, answer)
			assert.Contains(t, fmt.Sprint(answer["error"]), "migration up", request)
		}
		assert.Equal(t, "a", a.ok("GET", "/api/content/note/"+id, nil)["title"], "nothing is saved")
		_, err := u.Must(a.DB().Model("note")).Create(t.Context(), entity.New().Set("title", "x"))
		require.ErrorContains(t, err, "_content_versions")
	})
}
