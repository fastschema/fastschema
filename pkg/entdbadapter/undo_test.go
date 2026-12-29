package entdbadapter

import (
	"errors"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tables are what is left of a migration that did not end.
func TestUndoRenames(t *testing.T) {
	table := func(from, to string) *db.RenameItem { return &db.RenameItem{Type: "table", From: from, To: to} }
	column := func(table, from, to string) *db.RenameItem {
		return &db.RenameItem{Type: "column", SchemaNamespace: table, From: from, To: to}
	}
	noteToMemo := []*db.RenameItem{column("notes", "title", "headline"), table("notes", "memos")}

	for _, tt := range []struct {
		name     string
		exists   []string // tables with their columns
		planned  []*db.RenameItem
		expected []string
	}{
		{name: "no renames", exists: []string{"memos (headline)"}},
		{name: "nothing was done", exists: []string{"notes (title)"}, planned: noteToMemo},
		{name: "everything is gone", planned: noteToMemo},
		{
			name: "one was done", exists: []string{"notes (headline)"}, planned: noteToMemo,
			expected: []string{"ALTER TABLE `notes` RENAME COLUMN `headline` TO `title`"},
		},
		{
			name: "all were done", exists: []string{"memos (headline)"}, planned: noteToMemo,
			expected: []string{
				"ALTER TABLE `memos` RENAME TO `notes`",
				"ALTER TABLE `notes` RENAME COLUMN `headline` TO `title`",
			},
		},
		{
			name: "the old names are used again", exists: []string{"memos (headline, title)", "notes (x)"}, planned: noteToMemo,
			expected: []string{
				"ALTER TABLE `notes` RENAME TO `notes_old_1`",
				"ALTER TABLE `memos` RENAME TO `notes`",
				"ALTER TABLE `notes` RENAME COLUMN `title` TO `title_old_1`",
				"ALTER TABLE `notes` RENAME COLUMN `headline` TO `title`",
			},
		},
		{
			// The second table still has the name that the first one gets.
			name: "nothing of a chain was done", exists: []string{"a (x)", "b (y)"},
			planned: []*db.RenameItem{table("b", "c"), table("a", "b")},
		},
		{
			name: "a part of a chain was done", exists: []string{"a (x)", "c (y)"},
			planned:  []*db.RenameItem{table("b", "c"), table("a", "b")},
			expected: []string{"ALTER TABLE `c` RENAME TO `b`"},
		},
		{
			name: "a chain was done", exists: []string{"b (x)", "c (y)"},
			planned:  []*db.RenameItem{table("b", "c"), table("a", "b")},
			expected: []string{"ALTER TABLE `b` RENAME TO `a`", "ALTER TABLE `c` RENAME TO `b`"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client, err := NewTestClient(t.TempDir(), createSchemaBuilder())
			require.NoError(t, err)
			defer client.Close()
			for _, name := range tt.exists {
				_, err := client.DB().Exec("CREATE TABLE " + name)
				require.NoError(t, err)
			}
			managed := &managedObjects{
				config: client.Config(), atlas: utils.Must(getAtlasMigrateDriver(client.Dialect(), client.DB())),
			}
			plan := &undoPlan{ctx: t.Context(), managed: managed, dialect: client.Dialect()}
			require.NoError(t, plan.make(tt.planned))
			if tt.expected == nil {
				assert.Empty(t, plan.changes)
				return
			}
			statements, err := planChanges(t.Context(), managed.atlas, plan.changes)
			require.NoError(t, err)
			actual := []string{}
			for _, change := range statements.Changes {
				actual = append(actual, change.Cmd)
			}
			assert.Equal(t, tt.expected, actual)
		})
	}
}

// Renames that the database would refuse stop the migration before its first statement.
func TestImpossibleRenames(t *testing.T) {
	client, err := NewTestClient(t.TempDir(), createSchemaBuilder())
	require.NoError(t, err)
	defer client.Close()
	_, err = client.DB().Exec("CREATE TABLE notes (title, body)")
	require.NoError(t, err)
	_, err = client.DB().Exec("CREATE TABLE tags (name)")
	require.NoError(t, err)
	tables := func(names ...string) *db.Changes {
		changes := &db.Changes{}
		for i := 0; i < len(names); i += 2 {
			changes.RenameTables = append(changes.RenameTables, &db.RenameItem{From: names[i], To: names[i+1]})
		}
		return changes
	}
	columns := func(names ...string) *db.Changes {
		changes := &db.Changes{}
		for i := 0; i < len(names); i += 2 {
			changes.RenameFields = append(changes.RenameFields, &db.RenameItem{SchemaNamespace: "notes", From: names[i], To: names[i+1]})
		}
		return changes
	}

	for message, changes := range map[string]*db.Changes{
		"tags, which exists":        tables("notes", "tags"),
		"labels, which exists":      tables("notes", "labels", "tags", "labels"),
		"table notes not found":     tables("notes", "a", "notes", "b"),
		"notes.title not found":     columns("title", "a", "title", "b"),
		"notes are renamed to both": columns("title", "both", "body", "both"),
	} {
		planned := 0
		changes.Planned = func([]*db.RenameItem) error { planned++; return nil }
		assert.ErrorContains(t, client.(*Adapter).Migrate(t.Context(), changes, false), message)
		assert.Zero(t, planned, message)
	}

	changes := columns("title", "headline")
	changes.RenameTables = tables("notes", "memos").RenameTables
	stop, planned := errors.New("stop"), []*db.RenameItem{}
	changes.Planned = func(renames []*db.RenameItem) error { planned = renames; return stop }
	require.ErrorIs(t, client.(*Adapter).Migrate(t.Context(), changes, false), stop)
	assert.Equal(t, "column headline of notes (before: title), table memos (before: notes)", db.DescribeRenames(planned))
	_, err = client.DB().Exec("SELECT title FROM notes")
	assert.NoError(t, err, "nothing was done")
}
