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

// Two processes that do the same at the same time must not both think that they did it.
func TestOnlyOneProcessGetsAVersion(t *testing.T) {
	ctx := t.Context()
	builder, err := schema.NewBuilderFromSchemas("", nil, fs.SchemaVersion{})
	require.NoError(t, err)
	client, err := entdbadapter.NewClient(&db.Config{
		Driver: "sqlite", Name: filepath.Join(t.TempDir(), "schemas.db"), MigrationDir: t.TempDir(), Logger: logger.CreateMockLogger(true),
	}, builder)
	require.NoError(t, err)
	defer client.Close()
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
