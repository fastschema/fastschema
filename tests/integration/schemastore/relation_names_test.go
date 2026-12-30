package schemastore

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
	withStores(t, func(t *testing.T, d *target, store string) {
		dir := appDir(t, nil)
		a := d.start(t, dir, store)
		r := &relationNames{app: a, kind: "o2m", from: "doc", to: "tag"}
		r.create()
		d.exec(t, "ALTER TABLE docs ADD COLUMN mark_id "+map[string]string{"pgx": "uuid", "mysql": "char(36)", "sqlite": "uuid"}[d.config.Driver])
		a.stop()
		a = d.start(t, dir, store)
		before := a.content("docs")
		require.Contains(t, before, "mark_id=<nil>")
		require.NoError(t, a.create(textFields("other")))
		require.NoError(t, a.update("tag", withField(textFields("tag", "a"), r.relation("docs", "doc", "label", true))))
		assert.Equal(t, before, a.content("docs"))
	})
}

// A request that is sent again after a success gets the same answer, and changes nothing.
// It does not reach the database, so one is enough.
func TestRepeatedRenameOfARelation(t *testing.T) {
	onDatabases(t, nil, nil, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, nil), "files")
		forRelations(t, a, func(r *relationNames) {
			r.create()
			stale := []string{}
			if r.from == r.to {
				stale = []string{r.relation("label", r.to, "docs", false)}
			}
			twice := func(name, when string, change func() error) {
				t.Helper()
				for _, time := range []string{" once", " again"} {
					require.NoError(t, change(), when+time)
					r.check(name, when+time)
				}
			}
			twice("label", "one side", func() error { return r.rename("docs", "papers", "label", stale...) })
			if r.from == r.to {
				stale[0] = strings.Replace(stale[0], `"docs`, `"papers`, 1)
			}
			twice("mark", "both sides", func() error { return r.rename("papers", "pages", "mark", stale...) })
			twice("topic", "without the other side", func() error { return r.rename("pages", "books", "topic") })

			content := withField(textFields(r.from), r.relation("label", r.to, "docs", false))
			twice("label", "side with the column", func() error { return r.update(r.from, content, "topic"+r.end, "label"+r.end) })

			// Another name that never existed is not such a request.
			names := func() string { return encoded(t, u.Must(r.SchemaBuilder().Schema(r.from))) }
			before := names()
			require.Error(t, r.update(r.from, strings.Replace(content, `"label`+r.end+`", "label"`, `"last", "label"`, 1), "label"+r.end, "other", "other", "last"))
			assert.Equal(t, before, names())
		})
	})
}
