package entdbadapter

import (
	"slices"
	"strings"
	"testing"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	atlasSchema "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
)

func renamePlan(names ...string) *atlasMigrate.Plan {
	plan := &atlasMigrate.Plan{}
	for i := 0; i < len(names); i += 2 {
		plan.Changes = append(plan.Changes, &atlasMigrate.Change{
			Cmd:    "RENAME " + names[i] + " " + names[i+1],
			Source: &atlasSchema.RenameTable{From: &atlasSchema.Table{Name: names[i]}, To: &atlasSchema.Table{Name: names[i+1]}},
		})
	}
	return plan
}

func statements(plan *atlasMigrate.Plan) []string {
	result := []string{}
	if plan != nil {
		for _, change := range plan.Changes {
			result = append(result, change.Cmd)
		}
	}
	return result
}

func remove(table string) string {
	return `DELETE FROM "_content_versions" WHERE "table_name" = '` + table + `'`
}

func move(from, to string) string {
	return `UPDATE "_content_versions" SET "table_name" = '` + to + `' WHERE "table_name" = '` + from + `'`
}

func undoes(plan *atlasMigrate.Plan) map[atlasSchema.Change]*db.RenameItem {
	items := map[atlasSchema.Change]*db.RenameItem{}
	for _, change := range plan.Changes {
		rename := change.Source.(*atlasSchema.RenameTable)
		items[change.Source] = &db.RenameItem{Type: "table", From: rename.To.Name, To: rename.From.Name}
	}
	return items
}

func TestVersionMoves(t *testing.T) {
	never := func(string) bool { return false }
	moves := func(tables ...string) *versionMoves {
		m := &versionMoves{dialect: dialect.Postgres, tables: map[string]bool{}, always: never}
		for _, table := range tables {
			m.tables[table] = true
		}
		return m
	}

	plan := renamePlan("b", "c", "a", "b")
	moves("a", "b").add(plan)
	assert.Equal(t, []string{
		remove("c"), "RENAME b c", move("b", "c"), remove("b"), "RENAME a b", move("a", "b"),
	}, statements(plan))
	reverse, err := plan.Changes[2].ReverseStmts()
	assert.NoError(t, err)
	assert.Equal(t, []string{move("c", "b")}, reverse)

	plan = renamePlan("a", "b")
	moves().add(plan)
	assert.Equal(t, []string{"RENAME a b"}, statements(plan), "no versions, no other statements")

	plan = renamePlan("a", "A")
	moves("a").add(plan)
	assert.Equal(t, []string{remove("A"), "RENAME a A", move("a", "A")}, statements(plan), "the column is binary, so A is another table")

	plan = renamePlan("A", "a")
	moves("A", "a").back(plan, undoes(plan))
	assert.Equal(t, []string{"RENAME A a"}, statements(plan), "the versions of a are its own")

	plan = renamePlan("b", "a", "c", "b")
	moves("b", "c").back(plan, undoes(plan))
	assert.Equal(t, []string{move("b", "a"), "RENAME b a", move("c", "b"), "RENAME c b"}, statements(plan))

	plan = renamePlan("b", "a")
	moves("a").back(plan, undoes(plan))
	assert.Equal(t, []string{"RENAME b a"}, statements(plan), "MySQL has stopped before the versions were moved")

	plan = renamePlan("a", "a_old_1")
	moves("a").back(plan, nil)
	assert.Equal(t, []string{"RENAME a a_old_1"}, statements(plan), "the table is set aside")

	left := func(m *versionMoves, used ...string) []string {
		renames := []*db.RenameItem{{Type: "table", From: "b", To: "c"}, {Type: "table", From: "a", To: "b"}}
		changes, err := m.left(renames, func(from, _ string) (bool, error) { return slices.Contains(used, from), nil })
		assert.NoError(t, err)
		return statements(&atlasMigrate.Plan{Changes: changes})
	}
	assert.Equal(t, []string{move("a", "b")}, left(moves("a", "c")))
	assert.Equal(t, []string{move("a", "b")}, left(moves("a")), "b never had versions")
	assert.Empty(t, left(moves("a", "c"), "a"), "an older version of the app has made these versions")
	assert.Empty(t, left(moves("b", "c")), "everything was moved")
	assert.Empty(t, left(moves("b")), "the versions of b are those of the former a")
	assert.Empty(t, left(moves()))

	m := &versionMoves{dialect: dialect.MySQL}
	assert.Equal(t, `'a\\''b'`, m.text(`a\'b`))
}

// The migration knows the short names that PostgreSQL gives to tables.
func TestTableHasVersions(t *testing.T) {
	long := strings.Repeat("a", 70)
	schemas := []*schema.Schema{{Namespace: long, Versions: &schema.SchemaVersions{}}, {Namespace: "notes"}}
	assert.True(t, tableHasVersions(dialect.Postgres, schemas, long[:63]))
	assert.False(t, tableHasVersions(dialect.Postgres, schemas, long))
	assert.True(t, tableHasVersions(dialect.SQLite, schemas, long))
	assert.False(t, tableHasVersions(dialect.SQLite, schemas, long[:63]))
	assert.False(t, tableHasVersions(dialect.SQLite, schemas, "notes"), "it has no versions")
}
