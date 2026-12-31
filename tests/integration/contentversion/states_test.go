package contentversion

import (
	"fmt"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A transaction that has read something before must not store an old state, and no change may be
// without a version.
func TestOuterTransaction(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		if d.config.Driver == "sqlite" {
			t.Skip("SQLite has one transaction that writes")
		}
		a := d.start(t, appDir(t, both))
		one, two := a.create("tag", map[string]any{"name": "one"}), a.create("tag", map[string]any{"name": "two"})
		id := a.create("note", map[string]any{"title": "A"})
		path := "/api/content/note/" + id
		inTransaction := func(between, change map[string]any) error {
			return db.WithTx(a.DB(), t.Context(), func(tx db.Client) error {
				for _, name := range []string{"note", "tag"} {
					if _, err := db.Builder[*entity.Entity](tx, name).Get(t.Context()); err != nil {
						return err
					}
				}
				a.ok("PUT", path, between)
				_, err := db.Builder[*entity.Entity](tx, "note").Where(db.EQ("id", id)).Update(t.Context(), entity.NewEntityFromMap(change))
				return err
			})
		}

		if err := inTransaction(map[string]any{"title": "B"}, map[string]any{"title": "A"}); err != nil {
			require.Contains(t, d.name, "mariadb", "only MariaDB refuses to change a newer record: %v", err)
			assert.Equal(t, "1 create, 2 update", a.versions("notes", id))
			return
		}
		assert.Equal(t, "1 create, 2 update, 3 update", a.versions("notes", id))

		a.exec("DELETE FROM _content_versions")
		require.NoError(t, inTransaction(map[string]any{"title": "C", "tags": []map[string]any{{"id": one}, {"id": two}}}, map[string]any{"title": "D"}))
		assert.Equal(t, "1 baseline, 2 update, 3 update", a.versions("notes", id))
		titles := []any{}
		for number := range 3 {
			titles = append(titles, a.versionData(path, number+1)["title"])
		}
		assert.Equal(t, []any{"A", "C", "D"}, titles)
		assert.Len(t, a.versionData(path, 3)["tags"], 2)
	})
}

// The state right before a change is never lost, and its author is not the one of the change.
func TestStatesFromOutside(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		dir := appDir(t, both)
		a := d.start(t, dir)
		id, other := a.create("note", map[string]any{"title": "one"}), a.create("note", map[string]any{"title": "one"})
		path := "/api/content/note/" + id
		restart := func(content string) {
			require.NoError(t, a.Shutdown())
			require.NoError(t, u.WriteFile(dir+"/data/schemas/note.json", content))
			a = d.start(t, dir)
		}
		restart(strings.Replace(noteSchema, `"versions": {"keep": 5}, `, "", 1))
		a.ok("PUT", path, map[string]any{"title": "off"})
		restart(noteSchema)
		assert.Equal(t, "3", a.header("PUT", path+"?base_version=1", map[string]any{"title": "two"}, 200))
		assert.Equal(t, "1 create, 2 baseline, 3 update", a.versions("notes", id))
		between := a.ok("GET", path+"/versions/2", nil)
		assert.Equal(t, "off", between["data"].(map[string]any)["title"])
		assert.Equal(t, "system", between["actor_type"])

		a.exec("UPDATE notes SET title = 'byhand'")
		a.ok("PUT", path, map[string]any{"title": "byhand"})
		assert.Equal(t, "1 create, 2 baseline, 3 update", a.versions("notes", id), "nothing was changed")
		status, answer := a.send("PUT", `/api/content/note/update?filter={"title":"byhand"}`, map[string]any{"views": 1})
		require.Equal(t, 200, status, answer)
		assert.Equal(t, "1 create, 2 baseline, 3 update, 4 baseline, 5 update", a.versions("notes", id))
		assert.Equal(t, "1 create, 2 baseline, 3 update", a.versions("notes", other))

		// A new field without a value is not another state.
		restart(strings.Replace(noteSchema, `"fields": [`, `"fields": [{"type": "string", "name": "extra", "label": "Extra", "optional": true},`, 1))
		a.ok("PUT", "/api/content/note/"+other, map[string]any{"extra": "x"})
		assert.Equal(t, "1 create, 2 baseline, 3 update, 4 update", a.versions("notes", other))
	})
}

// Relations that versions do not store count too, for many records at once.
func TestChangesThatAreNotStored(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		note := strings.Replace(noteSchema, `{"keep": 5}`, `{"exclude": ["tags", "views"]}`, 1)
		a := d.start(t, appDir(t, map[string]string{"note": note, "tag": tagSchema}))
		tag, ids := a.create("tag", map[string]any{"name": "x"}), []string{}
		for i := range 3 {
			ids = append(ids, a.create("note", map[string]any{"title": fmt.Sprint(i), "views": i}))
		}
		status, answer := a.send("PUT", `/api/content/note/update?filter={"title":{"$neq":""}}`, map[string]any{"views": 2})
		require.Equal(t, 200, status, answer)
		assert.Equal(t, "1 create, 2 update", a.versions("notes", ids[0]))
		assert.Equal(t, "1 create", a.versions("notes", ids[2]), "it had the value already")

		path := "/api/content/note/" + ids[2]
		a.ok("PUT", path+"?base_version=1", map[string]any{"tags": []map[string]any{{"id": tag}}})
		a.ok("PUT", path, map[string]any{"title": "2"})
		assert.Equal(t, "1 create, 2 update", a.versions("notes", ids[2]))
		changes := a.ok("GET", path+"/versions/1?compare=2", nil)
		assert.Empty(t, changes["changed"])
		assert.Equal(t, true, changes["not_stored"])
		assert.Equal(t, []any{"tags"}, changes["not_stored_fields"])
	})
}
