package entdbadapter

import (
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tables and versions are what is left of a migration that did not end. The history has to
// follow the table with the content, and a table must never get the history of another one.
func TestVersionsAfterAnInterruptedMigration(t *testing.T) {
	table := func(from, to string) *db.RenameItem { return &db.RenameItem{Type: "table", From: from, To: to} }
	noteToMemo := []*db.RenameItem{table("notes", "memos")}
	chain := []*db.RenameItem{table("marks", "tags"), table("notes", "marks")}

	for _, tt := range []struct {
		name     string
		tables   []string
		records  []string          // the tables that have one
		versions map[string]string // the table that made a version by the name it is stored with
		planned  []*db.RenameItem
		resumed  bool // the change goes on instead of being undone
		renamed  bool // it is stored that all renames are done
		expected map[string]string
	}{
		{
			name: "undone", tables: []string{"memos"}, planned: noteToMemo,
			versions: map[string]string{"memos": "note"}, expected: map[string]string{"notes": "note"},
		},
		{
			name: "undone, the versions still have the old name", tables: []string{"memos"}, planned: noteToMemo,
			versions: map[string]string{"notes": "note"}, expected: map[string]string{"notes": "note"},
		},
		{
			name: "undone, an empty table has the old name", tables: []string{"memos", "notes"}, planned: noteToMemo, renamed: true,
			versions: map[string]string{"memos": "note"}, expected: map[string]string{"notes": "note"},
		},
		{
			name: "not clear, because it is not stored that the rename was done", tables: []string{"memos", "notes"}, planned: noteToMemo,
			versions: map[string]string{"memos": "note"}, expected: map[string]string{"memos": "note"},
		},
		{
			name: "not clear, so nothing is moved", tables: []string{"memos", "notes"}, records: []string{"notes"}, planned: noteToMemo,
			versions: map[string]string{"memos": "note"}, expected: map[string]string{"memos": "note"},
		},
		{
			name: "not clear, both have versions", tables: []string{"memos", "notes"}, records: []string{"notes"}, planned: noteToMemo,
			versions: map[string]string{"memos": "note", "notes": "new"}, expected: map[string]string{"memos": "note", "notes": "new"},
		},
		{
			name: "nothing was done, a removed table had the new name", tables: []string{"notes"}, planned: noteToMemo,
			versions: map[string]string{"memos": "former"}, expected: map[string]string{"memos": "former"},
		},
		{
			name: "undone, the empty table has versions of its own", tables: []string{"memos", "notes"}, planned: noteToMemo, renamed: true,
			versions: map[string]string{"memos": "note", "notes": "later"}, expected: map[string]string{"notes": "note", "notes_old_1": "later"},
		},
		{
			name: "resumed, the empty table has the versions", tables: []string{"memos", "notes"}, planned: noteToMemo, renamed: true, resumed: true,
			versions: map[string]string{"notes": "note"}, expected: map[string]string{"memos": "note"},
		},
		{
			name: "undone chain", tables: []string{"tags", "marks"}, planned: chain,
			versions: map[string]string{"tags": "mark", "marks": "note"}, expected: map[string]string{"marks": "mark", "notes": "note"},
		},
		{
			name: "undone chain, one table never had versions", tables: []string{"tags", "marks"}, planned: chain,
			versions: map[string]string{"marks": "note"}, expected: map[string]string{"notes": "note"},
		},
		{
			name: "resumed before the versions were moved", tables: []string{"memos"}, planned: noteToMemo, resumed: true,
			versions: map[string]string{"notes": "note"}, expected: map[string]string{"memos": "note"},
		},
		{
			name: "resumed in a chain", tables: []string{"tags", "notes"}, planned: chain, resumed: true,
			versions: map[string]string{"marks": "mark", "notes": "note"}, expected: map[string]string{"tags": "mark", "marks": "note"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client, err := NewTestClient(t.TempDir(), createSchemaBuilder())
			require.NoError(t, err)
			exec := func(statement string, args ...any) {
				t.Helper()
				_, err := client.DB().Exec(statement, args...)
				require.NoError(t, err)
			}
			exec("CREATE TABLE _content_versions (table_name, record_id, number, UNIQUE (table_name, record_id, number))")
			for _, name := range tt.tables {
				exec("CREATE TABLE " + name + " (title)")
			}
			for _, name := range tt.records {
				exec("INSERT INTO " + name + " VALUES ('a')")
			}
			for name, record := range tt.versions {
				exec("INSERT INTO _content_versions VALUES (?, ?, 1)", name, record)
			}

			changes := &db.Changes{Earlier: db.RenameState{Planned: tt.planned, Renamed: tt.renamed}, Undo: !tt.resumed}
			if tt.resumed {
				changes.RenameTables = tt.planned
			}
			require.NoError(t, client.(*Adapter).Migrate(t.Context(), changes, false))

			versions := map[string]string{}
			rows, err := client.DB().Query("SELECT table_name, record_id FROM _content_versions")
			require.NoError(t, err)
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				name, record := "", ""
				require.NoError(t, rows.Scan(&name, &record))
				versions[name] = record
			}
			require.NoError(t, rows.Err())
			assert.Equal(t, tt.expected, versions)
		})
	}
}

// A server that finds Notes and notes as the same table has nothing to rename, but the versions
// have the name in this case.
func TestVersionsOfATableInAnotherCase(t *testing.T) {
	client, err := NewTestClient(t.TempDir(), createSchemaBuilder())
	require.NoError(t, err)
	_, err = client.DB().Exec("CREATE TABLE Notes (title); CREATE TABLE _content_versions (table_name, number); INSERT INTO _content_versions VALUES ('Notes', 1)")
	require.NoError(t, err)
	atlas, err := getAtlasMigrateDriver(client.Dialect(), client.DB())
	require.NoError(t, err)
	managed := &managedObjects{config: &db.Config{}, driver: client.(*Adapter).driver, atlas: atlas}
	planned := []*db.RenameItem{{Type: "table", From: "notes", To: "Notes"}}
	moves, err := managed.versionMoves(t.Context(), planned)
	require.NoError(t, err)

	undo := &undoPlan{renameReader: &renameReader{ctx: t.Context(), managed: managed, anyCase: true}, moves: moves}
	require.NoError(t, undo.run(&db.Changes{Earlier: db.RenameState{Planned: planned}}, nil))
	name := ""
	require.NoError(t, client.DB().QueryRow("SELECT table_name FROM _content_versions").Scan(&name))
	assert.Equal(t, "notes", name)
}
