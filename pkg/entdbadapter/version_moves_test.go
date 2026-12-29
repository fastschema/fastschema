package entdbadapter

import (
	"testing"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	atlasSchema "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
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
	assert.Equal(t, []string{"RENAME a A", move("a", "A")}, statements(plan), "MySQL would delete the versions of a")

	// MySQL has stopped after the rename. The versions still have the old name.
	undo := moves("a")
	undo.undo = true
	plan = renamePlan("b", "a")
	undo.add(plan)
	assert.Equal(t, []string{"RENAME b a"}, statements(plan))

	renames := []*db.RenameItem{{Type: "table", From: "a", To: "b"}}
	assert.Equal(t, []string{move("a", "b")}, statements(moves("a").finish(nil, renames)))
	assert.Empty(t, statements(moves("a", "b").finish(nil, renames)))
	assert.Empty(t, statements(moves().finish(nil, renames)))

	m := &versionMoves{dialect: dialect.MySQL}
	assert.Equal(t, `'a\\''b'`, m.text(`a\'b`))
}
