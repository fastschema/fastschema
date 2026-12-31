package schemastore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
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

// An app can have such names from its files. It keeps working with the content of the tables, and
// what an older version has recorded under the long names is known.
func TestLongNamesFromFiles(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		if d.config.Driver != "pgx" {
			t.Skip("only PostgreSQL cuts names")
		}
		letters, wide := strings.Repeat("abcdefghij", 7), "x"+strings.Repeat("\u1ed3", 25)
		table := func(content, from, to string) string { return strings.Replace(content, `"`+from+`"`, `"`+to+`"`, 1) }
		relation := func(name, schema, field, kind, more string) string {
			return `{"type": "relation", "name": "` + name + `", "label": "R", "optional": true,
				"relation": {"schema": "` + schema + `", "field": "` + field + `", "optional": true, "type": "` + kind + `"` + more + `}}`
		}
		junction := `, "junction_table": "links_` + letters + `"`
		tag := withField(tagJSON, relation("notes", "note", "tag", "o2m", `, "owner": true`)+","+
			relation("marked", "note", "tags", "m2m", `, "owner": true`+junction))
		note := func(fields ...string) string {
			return withField(textFields("note", fields...), relation("tag", "tag", "notes", "o2m", "")+","+
				relation("tags", "tag", "marked", "m2m", junction))
		}
		dir := appDir(t, map[string]string{
			"tag": table(tag, "tags", wide), "note": table(note("a", "b"+letters), "notes", letters),
		})
		a := d.start(t, dir, "files")
		link, err := db.Create[*entity.Entity](t.Context(), a.DB(), entity.New().Set("name", "go"), "tag")
		require.NoError(t, err)
		a.add("note", "title", "first", "a", "content", "b"+letters, "long", "tag", link, "tags", []*entity.Entity{link})
		check := func(when string) {
			t.Helper()
			assert.Equal(t, []string{"content"}, a.values("note", "a"), when)
			record, err := db.Builder[*entity.Entity](a.DB(), "note").Select("tag", "tags").First(t.Context())
			require.NoError(t, err)
			assert.Contains(t, encoded(t, record.Get("tag")), `"go"`, when)
			assert.Contains(t, encoded(t, record.Get("tags")), `"go"`, when)
			assert.NotContains(t, a.logs(), "migration:", when)
		}
		check("first start")

		a.stop()
		for cut, long := range map[string]string{letters[:63]: letters, "x" + strings.Repeat("\u1ed3", 20): wide, ("links_" + letters)[:63]: "links_" + letters} {
			d.exec(t, "UPDATE fastschema_managed_objects SET table_name = '"+long+"' WHERE table_name = '"+cut+"'")
		}
		d.exec(t, "UPDATE fastschema_managed_objects SET name = 'b"+letters+"' WHERE name = 'b"+letters[:62]+"'")
		a = d.start(t, dir, "files")
		check("second start")
		long := 0
		require.NoError(t, a.DB().DB().QueryRow("SELECT COUNT(*) FROM fastschema_managed_objects WHERE octet_length(table_name) > 63").Scan(&long))
		assert.Zero(t, long)
		require.NoError(t, a.create(textFields("next")))
		require.NoError(t, a.update("note", table(note("a", "b"+letters, "c"), "notes", letters)))
		check("changes")
		require.ErrorContains(t, a.create(table(textFields("other"), "others", letters+"x")), "is too long")

		require.NoError(t, a.update("note", note("z", "b"+letters), "a", "z"))
		assert.Equal(t, []string{"content"}, a.values("note", "z"), "a shorter name")
		require.NoError(t, a.update("note", textFields("note", "z", "b"), "b"+letters, "b"))
		assert.Contains(t, a.logs(), "has the links of a removed relation")
		a.stop()
		a = d.start(t, dir, "files")
		assert.Equal(t, []string{"long"}, a.values("note", "b"))
	})
}

// PostgreSQL cuts the names of indexes too. The table and the column can both be short enough.
func TestLongIndexNamesFromFiles(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		if d.config.Driver != "pgx" {
			t.Skip("only PostgreSQL cuts names")
		}
		letters := strings.Repeat("abcdefghij", 7)
		in := func(content, table string) string { return strings.Replace(content, `"notes"`, `"`+table+`"`, 1) }
		unique := ` , "unique": true`
		field := map[string]string{"doc": letters[:58], "page": letters[:63], "book": letters}
		schemas := map[string]string{"note": in(textFields("note", "a"+unique), letters[:58])}
		for name, column := range field {
			schemas[name] = textFields(name, "a", column+unique)
		}
		dir := appDir(t, schemas)
		a := d.start(t, dir, "files")
		a.add("note", "title", "first", "a", "content")
		migrations := func() int {
			files, err := os.ReadDir(filepath.Join(dir, "data", "migrations"))
			require.NoError(t, err)
			return len(files)
		}
		before := migrations()
		require.NotZero(t, before)
		for range 2 {
			a.stop()
			a = d.start(t, dir, "files")
			assert.Equal(t, before, migrations())
		}
		require.NoError(t, a.create(textFields("next")))
		for name, column := range field {
			require.NoError(t, a.update(name, textFields(name, "a", "b", column+unique)))
		}
		require.NoError(t, a.update("note", in(textFields("note", "a"+unique, "b"), letters[:58])))
		assert.Equal(t, []string{"content"}, a.values("note", "a"))
		_, err := db.Create[*entity.Entity](t.Context(), a.DB(), entity.New().Set("title", "second").Set("a", "content"), "note")
		require.Error(t, err)

		// Older versions have recorded the long name. The index is still known as one of the app.
		a.stop()
		index := letters[:58] + "_a_key"
		d.exec(t, "UPDATE fastschema_managed_objects SET name = '"+index+"' WHERE name = '"+index[:63]+"'")
		write(t, dir, "note", in(textFields("note", "a", "b"), letters[:58]))
		a = d.start(t, dir, "files")
		a.add("note", "title", "second", "a", "content")
	})
}

func TestIndexNamesThatAreTheSameAfterTheyAreCut(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		if d.config.Driver != "pgx" {
			t.Skip("only PostgreSQL cuts names")
		}
		letters, unique := strings.Repeat("abcdefghij", 7), ` , "unique": true`
		for table, names := range map[string][2]string{
			letters[:62]: {letters[:62] + "_a_key", letters[:62] + "_b_key"},
			letters[:63]: {letters[:63], letters[:63] + "_a_key"},
		} {
			fields := []string{"a" + unique}
			if strings.HasSuffix(names[1], "_b_key") {
				fields = append(fields, "b"+unique)
			}
			note := strings.Replace(textFields("note", fields...), `"notes"`, `"`+table+`"`, 1)
			_, err := d.open(t, appDir(t, map[string]string{"note": note}), "files")
			require.ErrorContains(t, err, "PostgreSQL cuts names to 63 bytes")
			require.ErrorContains(t, err, names[0])
			require.ErrorContains(t, err, names[1])
		}
	})
}
