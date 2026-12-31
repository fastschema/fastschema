package schemastore

import (
	"fmt"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// textFields returns a schema with these fields. A field can have more properties after its name.
func textFields(schema string, fields ...string) string {
	items := []string{`{"type": "string", "name": "title", "label": "Title"}`}
	for _, field := range fields {
		name, more, _ := strings.Cut(field, " ")
		items = append(items, `{"type": "string", "name": "`+name+`", "label": "Field", "optional": true`+more+`}`)
	}
	return fmt.Sprintf(`{"name": "%s", "namespace": "%ss", "label_field": "title", "fields": [%s]}`, schema, schema, strings.Join(items, ","))
}

// Every field keeps its content if it gets a name that another field has in the same change.
func TestRenamesToUsedNames(t *testing.T) {
	const unique, index = ` , "unique": true`, ` , "sortable": true, "filterable": true`
	cases := map[string]struct {
		before, after []string
		fields        []string
		want          string // the content of the fields after the change, which is the old name of the field
	}{
		"chain":             {before: []string{"a", "b"}, after: []string{"b", "c"}, fields: []string{"b", "c", "a", "b"}, want: "b=a c=b"},
		"chain_backwards":   {before: []string{"a", "b"}, after: []string{"b", "c"}, fields: []string{"a", "b", "b", "c"}, want: "b=a c=b"},
		"three":             {before: []string{"a", "b", "c"}, after: []string{"b", "c", "d"}, fields: []string{"c", "d", "b", "c", "a", "b"}, want: "b=a c=b d=c"},
		"three_backwards":   {before: []string{"a", "b", "c"}, after: []string{"b", "c", "d"}, fields: []string{"a", "b", "b", "c", "c", "d"}, want: "b=a c=b d=c"},
		"three_mixed":       {before: []string{"a", "b", "c"}, after: []string{"b", "c", "d"}, fields: []string{"b", "c", "a", "b", "c", "d"}, want: "b=a c=b d=c"},
		"swap":              {before: []string{"a", "b"}, after: []string{"a", "b"}, fields: []string{"a", "b", "b", "a"}, want: "a=b b=a"},
		"circle":            {before: []string{"a", "b", "c"}, after: []string{"a", "b", "c"}, fields: []string{"a", "b", "b", "c", "c", "a"}, want: "a=c b=a c=b"},
		"chain_and_swap":    {before: []string{"a", "b", "c", "d"}, after: []string{"a", "b", "d", "e"}, fields: []string{"a", "b", "c", "d", "b", "a", "d", "e"}, want: "a=b b=a d=c e=d"},
		"new_field":         {before: []string{"a", "b"}, after: []string{"a", "b", "c"}, fields: []string{"a", "b", "b", "c"}, want: "a=<nil> b=a c=b"},
		"one_and_new_field": {before: []string{"a"}, after: []string{"a", "b"}, fields: []string{"a", "b"}, want: "a=<nil> b=a"},
		"unique":            {before: []string{"a" + unique, "b" + unique}, after: []string{"b" + unique, "c" + unique}, fields: []string{"a", "b", "b", "c"}, want: "b=a c=b"},
		"index":             {before: []string{"a" + index, "b"}, after: []string{"b" + index, "c"}, fields: []string{"a", "b", "b", "c"}, want: "b=a c=b"},
		"unique_swap":       {before: []string{"a" + unique, "b"}, after: []string{"a", "b" + unique}, fields: []string{"a", "b", "b", "a"}, want: "a=b b=a"},
	}
	onEachKind(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, nil), "files")
		for name, tt := range cases {
			t.Run(name, func(t *testing.T) {
				a := &app{App: a.App, t: t, log: a.log}
				require.NoError(t, a.create(textFields(name, tt.before...)))
				values := []any{"title", "first"}
				for _, field := range tt.before {
					field, _, _ = strings.Cut(field, " ")
					values = append(values, field, field)
				}
				a.add(name, values...)
				check := func() {
					t.Helper()
					found, columns := []string{}, []string{"title", "id", "created_at", "updated_at", "deleted_at"}
					for _, field := range tt.after {
						field, _, _ = strings.Cut(field, " ")
						found = append(found, field+"="+strings.Join(a.values(name, field), ","))
						columns = append(columns, field)
					}
					assert.Equal(t, tt.want, strings.Join(found, " "))
					assert.ElementsMatch(t, columns, a.columns(name+"s"))
				}
				require.NoError(t, a.update(name, textFields(name, tt.after...), tt.fields...))
				check()
				if !strings.Contains(name, "swap") && name != "circle" {
					require.NoError(t, a.update(name, textFields(name, tt.after...), tt.fields...), "the request is sent again")
					check()
				}
				a.add(name, "title", "second")
			})
		}
	})
}

// Every version has to accept the statements: an exchange, a column that is set aside and gets
// optional, and a relation and a table with new names.
func TestStatementsOfTheRenames(t *testing.T) {
	onAllDatabases(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"tag": tagJSON})
		a := d.start(t, dir, "database")
		content := func(relation string, fields ...string) string {
			return withField(textFields("note", fields...), `{"type": "relation", "name": "`+relation+`", "label": "Tags", "optional": true,
				"relation": {"schema": "tag", "field": "notes", "type": "m2m", "owner": true, "optional": true}}`)
		}
		require.NoError(t, a.create(content("tags", "a", "b", "c"+required)))
		a.add("note", "title", "first", "a", "a", "b", "b", "c", "c", "tags", []*entity.Entity{a.record("tag", "go")})
		require.NoError(t, a.update("note", content("tags", "a", "b", "c"+required), "a", "b", "b", "a"))
		assert.Equal(t, "a=b b=a c=c", a.content("notes"))
		after := strings.Replace(content("labels", "b", "c"), `"notes"`, `"memos"`, 1)
		require.NoError(t, a.update("note", after, "a", "c", "tags", "labels"))
		require.NoError(t, a.tryToAdd("note", "second"))
		a.stop()

		a = d.start(t, dir, "database")
		assert.Equal(t, "b=a c=b c_old_1=c", a.content("memos"))
		record, err := db.Builder[*entity.Entity](a.DB(), "note").Where(db.EQ("title", "first")).Select("labels.name").First(t.Context())
		require.NoError(t, err)
		assert.Contains(t, encoded(t, record), `"go"`)
	})
}

func (a *app) columns(table string) []string {
	a.t.Helper()
	rows, err := a.DB().DB().QueryContext(a.t.Context(), "SELECT * FROM "+table+" WHERE 1 = 0")
	require.NoError(a.t, err)
	defer rows.Close()
	columns, err := rows.Columns()
	require.NoError(a.t, err)
	return columns
}

// Tables and relations can be a chain as well.
func TestRenamesOfTablesToUsedNames(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{"note": noteJSON}), "files")
		for i, renames := range [][]string{
			{"two", "three", "one", "two"}, {"one", "two", "two", "three"}, {"one", "two", "two", "one"},
		} {
			for _, table := range []string{"one", "two"} {
				_, err := a.DB().DB().Exec(fmt.Sprintf("CREATE TABLE %s (is_%s int)", table, table))
				require.NoError(t, err)
			}
			data := updateData(t, noteJSON)
			data.RenameTables = tables(renames...)
			_, err := a.Services().Schema().Update(a.request("note"), data)
			if i == 2 { // Tables of two schemas cannot exchange their names in one change.
				require.ErrorContains(t, err, "table one cannot be renamed to two, which exists")
				assert.Equal(t, []string{"is_one"}, a.columns("one"))
				break
			}
			require.NoError(t, err, "%v", renames)
			assert.Equal(t, []string{"is_one"}, a.columns("two"))
			assert.Equal(t, []string{"is_two"}, a.columns("three"))
			for _, table := range []string{"two", "three"} {
				_, err := a.DB().DB().Exec("DROP TABLE " + table)
				require.NoError(t, err)
			}
		}
	})
}

// Such a change of relations is refused before it can lose the links. The database has no part
// in that, so one is enough.
func TestRenamesOfRelationsToUsedNames(t *testing.T) {
	onServers(t, nil, nil, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{"tag": tagJSON, "mark": strings.ReplaceAll(tagJSON, "tag", "mark")}), "files")
		for _, kind := range []string{"o2m", "m2m"} {
			for name, tt := range map[string]struct {
				second string // the target of the second relation, or "" for a text
				same   bool   // both targets have the same name for the way back
				fields []string
			}{
				"chain":           {second: "tag", fields: []string{"b", "c", "a", "b"}},
				"chain_backwards": {second: "tag", fields: []string{"a", "b", "b", "c"}},
				"swap":            {second: "tag", fields: []string{"a", "b", "b", "a"}},
				"targets":         {second: "mark", same: true, fields: []string{"a", "b", "b", "c"}},
				"targets_swap":    {second: "mark", same: true, fields: []string{"a", "b", "b", "a"}},
				"text":            {fields: []string{"a", "b", "b", "c"}},
				"text_swap":       {fields: []string{"a", "b", "b", "a"}},
			} {
				name = kind + "_" + name
				t.Run(name, func(t *testing.T) {
					a := &app{App: a.App, t: t, log: a.log}
					content := func(first, second string) string {
						relation := func(field, target, back string) string {
							return fmt.Sprintf(`{"type": "relation", "name": "%s", "label": "Tag", "optional": true,
								"relation": {"schema": "%s", "field": "%s%s", "type": "%s", "owner": %t, "optional": true}}`,
								field, target, name, back, kind, kind == "m2m")
						}
						fields := relation(first, "tag", map[bool]string{false: "_a"}[tt.same])
						if tt.second == "" {
							return withField(textFields(name, second), fields)
						}
						return withField(textFields(name), fields+","+relation(second, tt.second, map[bool]string{false: "_b"}[tt.same]))
					}
					require.NoError(t, a.create(content("a", "b")))
					link := func(target, name string) any {
						if target == "" {
							return name
						}
						record, err := db.Create[*entity.Entity](t.Context(), a.DB(), entity.New().Set("name", name), target)
						require.NoError(t, err)
						if kind == "m2m" {
							return []*entity.Entity{record}
						}
						return record
					}
					a.add(name, "title", "first", "a", link("tag", "from a"), "b", link(tt.second, "from b"))
					last := tt.fields[1]
					if last == "b" {
						last = tt.fields[3]
					}
					require.Error(t, a.update(name, content("b", last), tt.fields...))
					record, err := db.Builder[*entity.Entity](a.DB(), name).Select("id", "a", "b").First(t.Context())
					require.NoError(t, err)
					assert.Contains(t, encoded(t, record.Get("a")), `from a"`)
					assert.Contains(t, encoded(t, record.Get("b")), `from b"`)
				})
			}
		}
	})
}

// The file of the migration has the statements in the order that the database accepts.
func TestMigrationFileOfAChain(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": textFields("note", "a", "b")})
		d.start(t, dir, "files").stop()
		a := d.start(t, dir, "files", func(config *fs.Config) { config.DBConfig.MigrationMode = "manual" })
		a.add("note", "title", "first", "a", "a", "b", "b")
		require.NoError(t, a.update("note", textFields("note", "b", "c"), "a", "b", "b", "c"))
		assert.Equal(t, []string{"a"}, a.values("note", "b"))
		content := lastMigration(t, dir)
		first, second := strings.Index(content, "COLUMN"), strings.LastIndex(content, "COLUMN")
		assert.Contains(t, strings.ReplaceAll(string(content[first:second]), `"`, "`"), "TO `c`", content)
	})
}
