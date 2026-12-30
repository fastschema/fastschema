package schemastore

import (
	"fmt"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// relationNames is a relation that is renamed from the side without the column.
type relationNames struct {
	*app

	kind, from, to string // the schemas, "from" has the column
	end            string // of the names, because two junction tables cannot have the same one
}

// relation returns the field of one side.
func (r *relationNames) relation(name, schema, other string, owner bool, more ...string) string {
	return fmt.Sprintf(`{"type": "relation", "name": "%s", "label": "Relation", "optional": true, "relation":
		{"schema": "%s", "field": "%s", "type": "%s", "owner": %t, "optional": true%s}}`,
		name+r.end, schema, other+r.end, r.kind, owner, strings.Join(more, ""))
}

func (r *relationNames) create(more ...string) {
	r.t.Helper()
	label := r.relation("label", r.to, "docs", false, more...)
	if r.from == r.to {
		label += "," + r.relation("docs", r.to, "label", true)
	} else {
		require.NoError(r.t, r.app.create(textFields(r.to)))
	}
	require.NoError(r.t, r.app.create(withField(textFields(r.from), label)))

	target, err := db.Create[*entity.Entity](r.t.Context(), r.DB(), entity.New().Set("title", "target"), r.to)
	require.NoError(r.t, err)
	link := any(target)
	if r.kind == "m2m" {
		link = []*entity.Entity{target}
	}
	r.add(r.from, "title", "first", "label"+r.end, link)
}

// rename sends the names of both sides.
func (r *relationNames) rename(from, to, other string, more ...string) error {
	r.t.Helper()
	fields := strings.Join(append([]string{r.relation(to, r.from, other, true)}, more...), ",")
	return r.update(r.to, withField(textFields(r.to), fields), from+r.end, to+r.end)
}

// check looks for the content of the relation under the name.
func (r *relationNames) check(name, when string) {
	r.t.Helper()
	name += r.end
	record, err := db.Builder[*entity.Entity](r.DB(), r.from).Select("title", name).Where(db.EQ("title", "first")).First(r.t.Context())
	require.NoError(r.t, err, when)
	assert.Contains(r.t, encoded(r.t, record.Get(name)), `"title":"target"`, when)
	if r.kind != "m2m" {
		columns := strings.Join(r.columns(r.from+"s"), " ")
		assert.Contains(r.t, columns, name+"_id", when)
		assert.Equal(r.t, 2, strings.Count(columns, "_id")+strings.Count(" "+columns+" ", " id "), "%s: %s", when, columns)
	}
}

func forRelations(t *testing.T, a *app, test func(r *relationNames)) {
	t.Helper()
	for _, kind := range []string{"o2m", "o2o", "m2m"} {
		for _, target := range []string{"tag", "itself"} {
			t.Run(kind+"_"+target, func(t *testing.T) {
				r := &relationNames{app: &app{App: a.App, t: t, log: a.log, user: a.user}, kind: kind, from: "doc" + kind + target}
				r.to, r.end = r.from, "_own"
				if target == "tag" {
					r.to, r.end = "tag"+kind, ""
				}
				test(r)
			})
		}
	}
}

// The content stays with the relation, whichever side the request is for.
func TestRenameOfARelationFromTheOtherSide(t *testing.T) {
	withStores(t, func(t *testing.T, d *target, store string) {
		dir := appDir(t, map[string]string{"mark": strings.Replace(tagJSON, `"tag"`, `"mark"`, 1)})
		a := d.start(t, dir, store)
		forRelations(t, a, func(r *relationNames) {
			r.create()
			require.NoError(t, r.rename("docs", "papers", "mark"))
			r.check("mark", "after the change")
			require.NoError(t, r.rename("papers", "pages", "mark"))
			r.check("mark", "with a new name at one side")
			if r.from == r.to {
				// A client can name both renames.
				content := withField(textFields(r.to), r.relation("docs", r.from, "label", true))
				require.NoError(t, r.update(r.to, content, "pages"+r.end, "docs"+r.end, "mark"+r.end, "label"+r.end))
				r.check("label", "with both renames")
				require.NoError(t, r.rename("docs", "pages", "mark"))
			}
		})

		// The renames are undone after a failure.
		d.exec(t, "CREATE VIEW links AS SELECT 1 AS x")
		links := strings.NewReplacer(`"tag"`, `"mark"`, `"marked"`, `"%s"`).Replace(marksField)
		forRelations(t, a, func(r *relationNames) {
			require.Error(t, r.rename("pages", "books", "topic", fmt.Sprintf(links, "marked_"+r.from)))
			r.check("mark", "after a failure")
		})
		d.exec(t, "DROP VIEW links")
		a.stop()
		a = d.start(t, dir, store)
		forRelations(t, a, func(r *relationNames) {
			r.check("mark", "after a restart")
			require.NoError(t, r.rename("pages", "docs", "label"))
			r.check("label", "with the first names")
		})
	})
}

// A column with a declared name keeps it.
func TestRenameOfARelationWithItsOwnColumn(t *testing.T) {
	onDatabases(t, nil, nil, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, nil), "files")
		forRelations(t, a, func(r *relationNames) {
			if r.kind == "m2m" {
				return
			}
			r.create(`, "source_column": "topic"`)
			require.NoError(t, r.rename("docs", "papers", "mark"))
			record, err := db.Builder[*entity.Entity](r.DB(), r.from).Select("mark" + r.end).Where(db.EQ("title", "first")).First(t.Context())
			require.NoError(t, err)
			assert.Contains(t, encoded(t, record.Get("mark"+r.end)), `"title":"target"`)
			assert.NotContains(t, r.columns(r.from+"s"), "mark"+r.end+"_id")
		})
	})
}

// After such a rename, older versions had both columns. Nothing tells which content is right.
func TestRelationWithBothColumns(t *testing.T) {
	onDatabases(t, nil, nil, func(t *testing.T, d *target) {
		dir := appDir(t, nil)
		a := d.start(t, dir, "files")
		r := &relationNames{app: a, kind: "o2m", from: "doc", to: "tag"}
		r.create()
		d.exec(t, "ALTER TABLE docs ADD COLUMN mark_id uuid")
		a.stop()
		a = d.start(t, dir, "files")
		before := a.content("docs")
		require.Contains(t, before, "mark_id=<nil>")
		require.NoError(t, a.create(textFields("other")))
		require.NoError(t, a.update("tag", withField(textFields("tag", "a"), r.relation("docs", "doc", "label", true))))
		assert.Equal(t, before, a.content("docs"))
	})
}

// A relation to another schema is a new one. The links of the former one stay in their column.
func TestRenameOfARelationWithAnotherTarget(t *testing.T) {
	onDatabases(t, nil, nil, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, nil), "files")
		r := &relationNames{app: a, kind: "o2m", from: "doc", to: "tag"}
		r.create()
		require.NoError(t, a.create(textFields("page")))
		require.NoError(t, a.update("tag", withField(textFields("tag"), r.relation("papers", "page", "mark", true)), "docs", "papers"))
		assert.Contains(t, a.columns("docs"), "label_id")
		assert.Contains(t, a.columns("pages"), "mark_id")
	})
}
