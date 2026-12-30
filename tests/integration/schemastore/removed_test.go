package schemastore

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const required = ` , "optional": false`

// tryToAdd does not stop the test.
func (a *app) tryToAdd(name, title string) error {
	_, err := db.Create[*entity.Entity](a.t.Context(), a.DB(), entity.New().Set("title", title), name)
	return err
}

// New records do not have the column of a removed field, which stays with its content.
func TestNewRecordsAfterTheRemovalOfARequiredField(t *testing.T) {
	t.Parallel()
	withStores(t, func(t *testing.T, d *target, store string) {
		a := d.start(t, appDir(t, map[string]string{"tag": tagJSON}), store)
		number := `{"type": "int", "name": "size", "label": "Size"}`
		require.NoError(t, a.create(withField(textFields("note", "a", "b"+required, "c"+required+` , "unique": true`), number)))
		a.add("note", "title", "first", "a", "a", "b", "b", "c", "c", "size", 5)
		require.NoError(t, a.update("note", strings.ReplaceAll(textFields("note", "a"), `"notes"`, `"memos"`)))
		require.NoError(t, a.tryToAdd("note", "second"))
		require.NoError(t, a.tryToAdd("note", "third"))
		assert.Equal(t, "a=a b=b c=c size=5", a.content("memos"))

		// A field with this name gets the column again, and is required again if it can be.
		require.NoError(t, a.update("note", textFields("note", "a", "b")))
		assert.Equal(t, "a=a b=b c=c size=5", a.content("notes"))
	})
}

// A required relation has a column too. It loses its field if one of the schemas is changed or removed.
func TestNewRecordsAfterTheRemovalOfARequiredRelation(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{"tag": tagJSON, "mark": strings.ReplaceAll(tagJSON, "tag", "mark")}), "database")
		relation := func(name string) string {
			return `{"type": "relation", "name": "` + name + `", "label": "Tag", "relation": {"schema": "` + name + `", "field": "notes", "type": "o2m"}}`
		}
		require.NoError(t, a.create(withField(withField(textFields("note"), relation("tag")), relation("mark"))))
		tag, mark := a.record("tag", "one"), a.record("mark", "two")
		a.add("note", "title", "first", "tag", tag, "mark", mark)
		before := a.content("notes")
		require.Error(t, a.tryToAdd("note", "second"))

		require.NoError(t, a.update("tag", tagJSON))
		_, err := a.Services().Schema().Delete(a.request("mark"), nil)
		require.NoError(t, err)
		require.NoError(t, a.tryToAdd("note", "second"))
		assert.Equal(t, before, a.content("notes"))
	})
}

// record adds a record with a name and returns it with its id.
func (a *app) record(schema, name string) *entity.Entity {
	a.t.Helper()
	a.add(schema, "name", name)
	var id any
	require.NoError(a.t, a.DB().DB().QueryRow("SELECT id FROM "+schema+"s WHERE name = '"+name+"'").Scan(&id))
	if bytes, ok := id.([]byte); ok {
		id = string(bytes)
	}
	return entity.New(id)
}

// After a failed change, the field is required in the database as before.
func TestRequiredFieldAfterAFailedRemoval(t *testing.T) {
	t.Parallel()
	withStores(t, func(t *testing.T, d *target, store string) {
		a := d.start(t, appDir(t, map[string]string{"tag": tagJSON}), store)
		require.NoError(t, a.create(textFields("note", "a", "b"+required)))
		a.add("note", "title", "first", "a", "a", "b", "b")
		d.exec(t, "CREATE VIEW links AS SELECT 1 AS x")
		require.ErrorContains(t, a.update("note", withField(textFields("note", "a"), marksField)), "links")
		assert.Equal(t, "a=a b=b", a.content("notes"))
		_, err := a.DB().DB().Exec("INSERT INTO notes (id, title) SELECT 'x', 'x'")
		require.Error(t, err)
		a.add("note", "title", "second", "b", "b")
		_, err = a.DB().DB().Exec("UPDATE notes SET b = NULL")
		require.Error(t, err, "the column has to be required")
	})
}

// A start and a change of something else do not touch the table.
func TestColumnsThatWereLeftOverEarlier(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": textFields("note", "a", "b"+required), "tag": tagJSON})
		d.start(t, dir, "files").stop()
		require.NoError(t, os.WriteFile(filepath.Join(schemasOf(dir), "note.json"), []byte(textFields("note", "a")), 0o600))
		a := d.start(t, dir, "files")
		require.NoError(t, a.update("note", textFields("note", "a", "c")))
		require.NoError(t, a.create(strings.ReplaceAll(tagJSON, "tag", "mark")))
		require.ErrorContains(t, a.tryToAdd("note", "first"), "b")

		// The docs name this way to correct it.
		require.NoError(t, a.update("note", textFields("note", "a", "b")))
		require.NoError(t, a.update("note", textFields("note", "a")))
		require.NoError(t, a.tryToAdd("note", "first"))
	})
}

// With manual migrations, the file has the same statement.
func TestMigrationFileOfARemovedRequiredField(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": textFields("note", "a", "b"+required)})
		d.start(t, dir, "files").stop()
		a := d.start(t, dir, "files", func(config *fs.Config) { config.DBConfig.MigrationMode = "manual" })
		require.NoError(t, a.update("note", textFields("note", "a")))
		require.NoError(t, a.tryToAdd("note", "first"))
		assert.Contains(t, strings.ReplaceAll(lastMigration(t, dir), `"`, "`"), "`b`")
	})
}

func lastMigration(t *testing.T, dir string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "data", "migrations", "*.sql"))
	require.NoError(t, err)
	slices.Sort(files)
	content, err := os.ReadFile(files[len(files)-1])
	require.NoError(t, err)
	return string(content)
}

// content returns what the first record has in the columns, without the ones of every table.
func (a *app) content(table string) string {
	a.t.Helper()
	found := []string{}
	for _, column := range slices.Sorted(slices.Values(a.columns(table))) {
		if slices.Contains([]string{"title", "id", "created_at", "updated_at", "deleted_at"}, column) {
			continue
		}
		var value any
		require.NoError(a.t, a.DB().DB().QueryRowContext(a.t.Context(), "SELECT "+column+" FROM "+table+" WHERE title = 'first'").Scan(&value))
		if bytes, ok := value.([]byte); ok {
			value = string(bytes)
		}
		found = append(found, fmt.Sprintf("%s=%v", column, value))
	}
	return strings.Join(found, " ")
}

// A new field with the name of a removed one gets its column again, with the content.
func TestNewFieldWithTheNameOfARemovedField(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, nil), "files")
		require.NoError(t, a.create(textFields("note", "a", "b")))
		a.add("note", "title", "first", "a", "a", "b", "b")
		require.NoError(t, a.update("note", textFields("note", "a")))
		require.NoError(t, a.update("note", textFields("note", "a", "b")))
		assert.Equal(t, "a=a b=b", a.content("notes"))
	})
}

// An app can have a relation with the table of a schema from its files. The table still belongs
// to the schema if the relation is removed.
func TestRemovedRelationWithTheTableOfASchema(t *testing.T) {
	t.Parallel()
	withStores(t, func(t *testing.T, d *target, store string) {
		dir := appDir(t, map[string]string{"cat": textFields("cat")})
		a := d.start(t, dir, "files")
		a.add("cat", "title", "content")
		a.stop()
		for name, tags := range map[string][3]string{"post": {"tag", "posts", "true"}, "tag": {"post", "tags", "false"}} {
			write(t, dir, name, strings.TrimSuffix(textFields(name), "]}")+`, {"type": "relation", "name": "`+tags[0]+`s", "label": "R",
				"optional": true, "relation": {"schema": "`+tags[0]+`", "field": "`+tags[1]+`", "type": "m2m", "owner": `+tags[2]+`,
				"optional": true, "junction_table": "cats"}}]}`)
		}
		a = d.start(t, dir, store)
		require.NoError(t, a.update("post", textFields("post")))
		assert.Equal(t, []string{"content"}, a.values("cat", "title"), a.logs())
	})
}
