package schemastore

import (
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestClient(t *testing.T) db.Client {
	t.Helper()
	builder, err := schema.NewBuilderFromSchemas("", nil, fs.SchemaVersion{})
	require.NoError(t, err)
	client, err := entdbadapter.NewClient(&db.Config{
		Driver: "sqlite", Name: filepath.Join(t.TempDir(), "schemas.db"), MigrationDir: t.TempDir(), Logger: logger.CreateMockLogger(true),
	}, builder)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// What the store tells the next migration if it cannot store the renames: before a statement
// nothing has changed, after it the renames are known anyway.
func TestRenamesOfAChange(t *testing.T) {
	client := newTestClient(t)
	store := NewDatabase(Options{Logger: logger.CreateMockLogger(true)})
	store.table = tableOf(client)
	require.NoError(t, store.table.insert(t.Context(), &fs.SchemaVersion{
		Version: 1, State: StatePending, Schemas: "{}", Changes: "{}", Owner: store.owner,
	}))
	fields := []*db.RenameItem{{Type: "column", From: "a", To: "b", SchemaNamespace: "n"}}
	removed := []*db.RenameItem{{Type: "column", From: "c", SchemaNamespace: "n"}}
	store.begin(&change{version: 1, changes: storedChanges{RenameFields: fields, RemovedColumns: removed}, interrupted: true})
	defer store.Close()
	stored := func() string {
		row, err := store.table.get(t.Context(), 1)
		require.NoError(t, err)
		return row.Changes
	}
	fail := func(from, to string) {
		_, err := client.DB().Exec("ALTER TABLE " + from + " RENAME TO " + to)
		require.NoError(t, err)
	}
	const table = fs.SchemaVersionTable
	planned, renamed := db.RenameState{Planned: fields}, db.RenameState{Planned: fields, Renamed: true}

	changes := store.Changes(nil)
	assert.Equal(t, fields, changes.RenameFields)
	assert.Equal(t, removed, changes.RemovedColumns)
	assert.Empty(t, changes.Earlier)
	require.NoError(t, changes.Renames.Before(planned))
	assert.NotContains(t, stored(), "renamed")
	assert.Equal(t, planned, store.Changes(nil).Earlier)

	fail(table, "away")
	require.ErrorContains(t, changes.Renames.After(renamed), "storing the renames")
	assert.Equal(t, renamed, store.Changes(nil).Earlier, "the renames are done")
	require.Error(t, changes.Renames.Before(planned))
	assert.Equal(t, renamed, store.Changes(nil).Earlier, "nothing is undone")
	fail("away", table)

	require.NoError(t, changes.Renames.After(renamed))
	assert.Contains(t, stored(), `"renamed":true`)
	// The row can be another one than expected, because the answer to a statement was lost.
	_, err := store.table.change(t.Context(), 1, store.owner, map[string]any{"changes": "{}"})
	require.NoError(t, err)
	require.NoError(t, changes.Renames.After(renamed))
	assert.Contains(t, stored(), `"renamed":true`)

	store.change.abandon(nil)
	changes = store.Changes(nil)
	assert.True(t, changes.Undo)
	assert.Empty(t, changes.RenameFields)
	require.NoError(t, changes.Renames.After(db.RenameState{}))
	assert.NotContains(t, stored(), "planned")
	assert.Contains(t, stored(), "rename_fields")
}

// Two processes that do the same at the same time must not both think that they did it.
func TestOnlyOneProcessGetsAVersion(t *testing.T) {
	ctx := t.Context()
	client := newTestClient(t)
	table := tableOf(client)

	row := func(owner string) *fs.SchemaVersion {
		return &fs.SchemaVersion{Version: 1, State: StatePending, Schemas: "{}", Changes: "{}", Owner: owner, LeaseUntil: 100}
	}
	require.NoError(t, table.insert(ctx, row("first")))
	assert.ErrorIs(t, table.insert(ctx, row("second")), errTaken)
	assert.NoError(t, table.insert(ctx, row("first")), "the answer to the first try was lost")

	for _, tt := range []struct {
		owner string
		now   int64
		want  bool
	}{{"early", 100, false}, {"one", 101, true}, {"two", 101, false}} {
		claimed, err := table.claim(ctx, 1, tt.now, 200, tt.owner)
		require.NoError(t, err)
		assert.Equal(t, tt.want, claimed, tt.owner)
	}
	changed, err := table.change(ctx, 1, "first", map[string]any{"state": StateFailed})
	require.NoError(t, err)
	assert.False(t, changed, "the version belongs to another process now")
	changed, err = table.change(ctx, 1, "one", map[string]any{"state": StateApplied})
	require.NoError(t, err)
	assert.True(t, changed)
	claimed, err := table.claim(ctx, 1, 999, 1200, "late")
	require.NoError(t, err)
	assert.False(t, claimed, "it is finished")
}
