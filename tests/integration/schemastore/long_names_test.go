package schemastore

import (
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// PostgreSQL cuts names after 63 bytes, so a rename to a longer one is refused.
func TestRenamesToLongNames(t *testing.T) {
	t.Parallel()
	withStores(t, func(t *testing.T, d *target, store string) {
		dir := appDir(t, nil)
		a := d.start(t, dir, store)
		for name, long := range map[string]string{"letter": strings.Repeat("abcdefghij", 7), "wide": strings.Repeat("\u1ed3", 25)} {
			for _, kind := range []string{"field", "table"} {
				name := name + kind
				require.NoError(t, a.create(textFields(name, "a")))
				a.add(name, "title", "first", "a", "content")
				field, err := "a", error(nil)
				if kind == "field" {
					err = a.update(name, textFields(name, long), "a", long)
				} else {
					err = a.update(name, strings.Replace(textFields(name, "a"), `"`+name+`s"`, `"`+long+`"`, 1))
				}
				if d.config.Driver == "pgx" {
					require.ErrorContains(t, err, "is too long")
				}
				if err == nil && kind == "field" {
					field = long
				}
				assert.Equal(t, []string{"content"}, a.values(name, field), a.logs())
				require.NoError(t, a.create(textFields(name+"next", "a")))
			}
		}
		a.stop()
		d.start(t, dir, store)
	})
}

// A new name that PostgreSQL would cut is refused before anything is changed.
func TestNewLongNames(t *testing.T) {
	t.Parallel()
	withStores(t, func(t *testing.T, d *target, store string) {
		if d.config.Driver != "pgx" {
			t.Skip("only PostgreSQL cuts names")
		}
		dir := appDir(t, nil)
		a := d.start(t, dir, store)
		require.NoError(t, a.create(textFields("tag")))
		require.NoError(t, a.create(textFields("note", "a")))
		before := filesOf(t, schemasOf(dir))

		long, id := strings.Repeat("x", 64), strings.Repeat("y", 61)
		relation := func(schema, name, more string) string {
			return strings.TrimSuffix(textFields(schema), "]}") + `, {"type": "relation", "name": "` + name + `", "label": "R",
				"optional": true, "relation": {"schema": "tag", "field": "backs", "optional": true, ` + more + `}}]}`
		}
		m2m := `"type": "m2m", "owner": true`
		for name, change := range map[string]func(schema string) string{
			"field":            func(schema string) string { return textFields(schema, long) },
			"unique field":     func(schema string) string { return textFields(schema, long[:54]+` , "unique": true`) },
			"namespace":        func(schema string) string { return strings.Replace(textFields(schema), schema+"s", long, 1) },
			"generated column": func(schema string) string { return relation(schema, id, `"type": "o2m"`) },
			"generated table":  func(schema string) string { return relation(schema, id, m2m) },
			"junction table":   func(schema string) string { return relation(schema, "tags", m2m+`, "junction_table": "`+long+`"`) },
			"junction column": func(schema string) string {
				return relation(schema, "tags", m2m+`, "junction_table": "t", "source_column": "`+long+`"`)
			},
		} {
			for kind, err := range map[string]error{
				"create": a.create(change("page")), "import": a.importSchema(change("page")), "update": a.update("note", change("note")),
			} {
				require.ErrorContains(t, err, "is too long", "%s with %s", kind, name)
				var refused *errors.Error
				require.ErrorAs(t, err, &refused)
				assert.Equal(t, 400, refused.Status, "%s with %s", kind, name)
			}
		}
		assert.Equal(t, before, filesOf(t, schemasOf(dir)))
		require.NoError(t, a.update("note", textFields("note", "a", long[1:]+` , "sortable": true`, long[:53]+` , "unique": true`)))
		require.NoError(t, a.create(relation("page", id[1:], `"type": "o2m"`)))
		require.NoError(t, a.create(strings.Replace(relation("book", long[1:], m2m+`, "junction_table": "`+long[2:]+`"`), "backs", "books", 1)))
		require.NoError(t, a.create(textFields("next")))
		a.stop()
		d.start(t, dir, store)
	})
}

func TestNamesThatAreTheSameAfterTheyAreCut(t *testing.T) {
	t.Parallel()
	withStores(t, func(t *testing.T, d *target, store string) {
		if d.config.Driver != "pgx" {
			t.Skip("only PostgreSQL cuts names")
		}
		long := strings.Repeat("x", 63)
		_, err := d.open(t, appDir(t, map[string]string{"note": textFields("note", long+"1", long+"2")}), store)
		require.ErrorContains(t, err, "PostgreSQL cuts names to 63 bytes")
	})
}

// A name that is too long can be corrected in an app that has it from the files.
func TestRenameOfALongName(t *testing.T) {
	t.Parallel()
	withStores(t, func(t *testing.T, d *target, store string) {
		long := strings.Repeat("abcdefghij", 6) + "abcd"
		dir := appDir(t, map[string]string{"note": textFields("note", long)})
		a := d.start(t, dir, store)
		a.add("note", "title", "first", long, "content")
		require.NoError(t, a.update("note", textFields("note", "b"), long, "b"))
		assert.Equal(t, []string{"content"}, a.values("note", "b"))
		a.stop()
		d.start(t, dir, store)
	})
}

// The command compares the files with the schemas of the database. Without any, the app can
// have the tables already.
func TestCommandImportsLongNames(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		if d.config.Driver != "pgx" {
			t.Skip("only PostgreSQL cuts names")
		}
		dir := appDir(t, map[string]string{"note": textFields("note", strings.Repeat("a", 64))})
		_, err := fastschema.ImportSchemas(d.configFor(dir, "database"), "", false)
		require.NoError(t, err)

		write(t, dir, "note", textFields("note", strings.Repeat("a", 64), strings.Repeat("b", 64)))
		_, err = fastschema.ImportSchemas(d.configFor(dir, "database"), "", false)
		require.ErrorContains(t, err, strings.Repeat("b", 64)+"' in the table 'notes' is too long")
		write(t, dir, "note", textFields("note", strings.Repeat("a", 63)))
		_, err = fastschema.ImportSchemas(d.configFor(dir, "database"), "", false)
		require.NoError(t, err)
	})
}
