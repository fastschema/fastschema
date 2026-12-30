package schemastore

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The column of a removed field is set aside if another field gets its name.
func TestRenamesToTheNameOfARemovedField(t *testing.T) {
	const unique = ` , "unique": true`
	type step struct {
		fields  []string
		renames []string
	}
	cases := map[string]struct {
		before []string
		steps  []step
		want   string // the content of the columns, which is the old name of the field
	}{
		"removed_before":  {before: []string{"a", "b"}, steps: []step{{fields: []string{"a"}}, {[]string{"b"}, []string{"a", "b"}}}, want: "b=a b_old_1=b"},
		"in_one_change":   {before: []string{"a", "b"}, steps: []step{{[]string{"b"}, []string{"a", "b"}}}, want: "b=a b_old_1=b"},
		"new_field":       {before: []string{"a", "b"}, steps: []step{{fields: []string{"a"}}, {[]string{"a", "b"}, []string{"a", "b"}}}, want: "a=<nil> b=a b_old_1=b"},
		"chain":           {before: []string{"a", "b", "c"}, steps: []step{{fields: []string{"a", "b"}}, {[]string{"b", "c"}, []string{"a", "b", "b", "c"}}}, want: "b=a c=b c_old_1=c"},
		"chain_in_one":    {before: []string{"a", "b", "c"}, steps: []step{{[]string{"b", "c"}, []string{"a", "b", "b", "c"}}}, want: "b=a c=b c_old_1=c"},
		"swap_and_rename": {before: []string{"a", "b", "c", "d"}, steps: []step{{[]string{"a", "b", "d"}, []string{"a", "b", "c", "d", "b", "a"}}}, want: "a=b b=a d=c d_old_1=d"},
		"two":             {before: []string{"a", "b", "c", "d"}, steps: []step{{[]string{"b", "d"}, []string{"a", "b", "c", "d"}}}, want: "b=a b_old_1=b d=c d_old_1=d"},
		"twice": {before: []string{"a", "b", "c"}, steps: []step{
			{[]string{"b", "c"}, []string{"a", "b"}}, {[]string{"b"}, []string{"c", "b"}},
		}, want: "b=c b_old_1=b b_old_2=a"},
		"required":        {before: []string{"a", "b" + required}, steps: []step{{[]string{"b"}, []string{"a", "b"}}}, want: "b=a b_old_1=b"},
		"required_before": {before: []string{"a", "b" + required}, steps: []step{{fields: []string{"a"}}, {[]string{"b"}, []string{"a", "b"}}}, want: "b=a b_old_1=b"},
		"both_required":   {before: []string{"a" + required, "b" + required}, steps: []step{{[]string{"b" + required}, []string{"a", "b"}}}, want: "b=a b_old_1=b"},
		"both_unique":     {before: []string{"a" + unique, "b" + unique}, steps: []step{{[]string{"b" + unique}, []string{"a", "b"}}}, want: "b=a b_old_1=b"},
	}
	for _, store := range []string{"files", "database"} {
		t.Run(store, func(t *testing.T) {
			onEachKind(t, func(t *testing.T, d *target) {
				a := d.start(t, appDir(t, nil), store)
				for name, tt := range cases {
					t.Run(name, func(t *testing.T) {
						a := &app{App: a.App, t: t, log: a.log, user: a.user}
						require.NoError(t, a.create(textFields(name, tt.before...)))
						values := []any{"title", "first"}
						for _, field := range tt.before {
							field, _, _ = strings.Cut(field, " ")
							values = append(values, field, field)
						}
						a.add(name, values...)
						check := func(when string) {
							t.Helper()
							assert.Equal(t, tt.want, a.content(name+"s"), when)
						}
						for _, step := range tt.steps {
							require.NoError(t, a.update(name, textFields(name, step.fields...), step.renames...))
						}
						check("after the change")
						assert.Contains(t, a.logs(), "of table "+name+"s")
						last := tt.steps[len(tt.steps)-1]
						if !strings.Contains(name, "swap") {
							require.NoError(t, a.update(name, textFields(name, last.fields...), last.renames...))
							check("the request is sent again")
						}
						values = []any{"title", "second"}
						for _, field := range last.fields {
							field, _, _ = strings.Cut(field, " ")
							values = append(values, field, "new "+field)
						}
						a.add(name, values...)
						assert.Equal(t, []string{"first", "second"}, slices.Sorted(slices.Values(a.values(name, "title"))))
					})
				}
			})
		})
	}
}

// A relation gets the column of a removed one in the same way. MySQL also keeps an index with
// the name of its foreign key.
func TestRenameOfARelationToTheNameOfARemovedOne(t *testing.T) {
	relations := func(fields ...string) string {
		items := []string{`{"type": "string", "name": "title", "label": "Title"}`}
		for _, field := range fields {
			items = append(items, `{"type": "relation", "name": "`+field+`", "label": "Tag", "optional": true,
				"relation": {"schema": "tag", "field": "notes_`+field+`", "type": "o2m", "optional": true}}`)
		}
		return `{"name": "note", "namespace": "notes", "label_field": "title", "fields": [` + strings.Join(items, ",") + `]}`
	}
	onEachKind(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{"tag": tagJSON}), "files")
		require.NoError(t, a.create(relations("a", "b", "c")))
		values, names := []any{"title", "first"}, []string{}
		for _, field := range []string{"a", "b", "c"} {
			tag := a.record("tag", "tag "+field)
			values, names = append(values, field, tag), append(names, fmt.Sprint(tag.ID()), field)
		}
		a.add("note", values...)
		check := func(want string) {
			t.Helper()
			assert.Equal(t, want, strings.NewReplacer(names...).Replace(a.content("notes")))
		}
		require.NoError(t, a.update("note", relations("a", "c")))
		require.NoError(t, a.update("note", relations("b", "c"), "a", "b"))
		check("b_id=a b_id_old_1=b c_id=c")
		a.add("note", "title", "second", "b", a.record("tag", "new"))

		// The names of the column and of its index are already used.
		require.NoError(t, a.update("note", relations("c")))
		require.NoError(t, a.update("note", relations("b"), "c", "b"))
		check("b_id=c b_id_old_1=b b_id_old_2=a")

		// A relation is not renamed to one that the same change removes.
		require.NoError(t, a.update("note", relations("a", "b")))
		require.ErrorContains(t, a.update("note", relations("b"), "a", "b"), "not found")
		check("a_id=<nil> b_id=c b_id_old_1=b b_id_old_2=a")
	})
}

// The migration file sets the old column aside too.
func TestMigrationFileOfARenameToARemovedField(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": textFields("note", "a", "b"+required)})
		d.start(t, dir, "files").stop()
		a := d.start(t, dir, "files", func(config *fs.Config) { config.DBConfig.MigrationMode = "manual" })
		a.add("note", "title", "first", "a", "a", "b", "b")
		require.NoError(t, a.update("note", textFields("note", "b"), "a", "b"))
		assert.Equal(t, "b=a b_old_1=b", a.content("notes"))
		require.NoError(t, a.tryToAdd("note", "second"))
		file := strings.ReplaceAll(lastMigration(t, dir), `"`, "`")
		aside, renamed := strings.Index(file, "RENAME COLUMN `b` TO `b_old_1`"), strings.Index(file, "RENAME COLUMN `a` TO `b`")
		assert.True(t, aside >= 0 && aside < renamed, file)
	})
}

// The column has its new name already, because it was renamed by hand, or by a change with
// files that has failed. It is not the one of a removed field.
func TestRequestAfterTheColumnWasRenamed(t *testing.T) {
	before, after := textFields("note", "a"), textFields("note", "z")
	for name, restart := range map[string]bool{"at once": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			check := func(t *testing.T, d *target, a *app, dir, store string) {
				if restart {
					a.stop()
					a = d.start(t, dir, store) // It adds an empty column a.
				}
				require.NoError(t, a.update("note", after, "a", "z"))
				assert.Equal(t, []string{"content"}, a.values("note", "z"), a.content("notes"))
				require.NoError(t, a.update("note", after, "a", "z"))
				assert.Equal(t, []string{"content"}, a.values("note", "z"), a.content("notes"))
			}
			t.Run("by hand", func(t *testing.T) {
				withStores(t, func(t *testing.T, d *target, store string) {
					dir := appDir(t, map[string]string{"note": before})
					a := d.start(t, dir, store)
					a.add("note", "title", "first", "a", "content")
					d.exec(t, "ALTER TABLE notes RENAME COLUMN a TO z")
					check(t, d, a, dir, store)
				})
			})
			t.Run("by a failed change", func(t *testing.T) {
				onEachKind(t, func(t *testing.T, d *target) {
					if d.name == "sqlite" {
						t.Skip("it has no server")
					}
					dir := appDir(t, map[string]string{"note": before})
					server := newProxy(t, d.config.Host+":"+d.config.Port, 3*time.Second)
					a := d.start(t, dir, "files", func(config *fs.Config) { config.DBConfig.Port = server.port() })
					a.add("note", "title", "first", "a", "content")
					server.cutAfter(utils.If(d.config.Driver == "mysql", "(?i)RENAME COLUMN", "(?i)^.{0,12}commit"))
					require.Error(t, a.update("note", after, "a", "z"))
					assert.Contains(t, a.logs(), "not known whether its renames were undone: column z of notes (before: a)")
					a.waitForServer()
					check(t, d, a, dir, "files")
				})
			})
		})
	}
}

// Version 0.19 did not record the columns of removed fields, so nothing tells them from
// renamed ones.
func TestRenameToAColumnThatWasLeftOverEarlier(t *testing.T) {
	withStores(t, func(t *testing.T, d *target, store string) {
		a := d.start(t, appDir(t, nil), store)
		for _, name := range []string{"note", "page"} {
			require.NoError(t, a.create(textFields(name, "a", "b")))
			a.add(name, "title", "first", "a", "a", "b", "b")
			require.NoError(t, a.update(name, textFields(name, "a")))
		}
		d.exec(t, "DELETE FROM fastschema_managed_objects WHERE name = 'b'")

		// The docs name both ways to correct it: before and after the rename.
		require.NoError(t, a.update("note", textFields("note", "a", "b")))
		require.NoError(t, a.update("note", textFields("note", "a")))
		require.NoError(t, a.update("note", textFields("note", "b"), "a", "b"))
		assert.Equal(t, "b=a b_old_1=b", a.content("notes"))

		require.NoError(t, a.update("page", textFields("page", "b"), "a", "b"))
		assert.Equal(t, "a=a b=b", a.content("pages"), "the rename is skipped")
		require.NoError(t, a.update("page", textFields("page", "c"), "b", "c"))
		require.NoError(t, a.update("page", textFields("page", "a", "c")))
		require.NoError(t, a.update("page", textFields("page", "b", "c"), "a", "b"))
		assert.Equal(t, "b=a c=b", a.content("pages"))
	})
}
