package entdbadapter

import (
	"context"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlanRenames(t *testing.T) {
	ctx := context.Background()
	client, err := NewTestClient(t.TempDir(), createSchemaBuilder())
	require.NoError(t, err)
	adapter := client.(*Adapter)
	driver := utils.Must(getAtlasMigrateDriver(adapter.Dialect(), adapter.DB()))
	field := func(table, from, to string) *db.RenameItem {
		return &db.RenameItem{SchemaNamespace: table, From: from, To: to}
	}
	table := func(from, to string) *db.RenameItem { return &db.RenameItem{From: from, To: to} }

	for _, tt := range []struct {
		name     string
		changes  *db.Changes
		expected []string
		err      string
	}{
		{name: "nothing", changes: &db.Changes{}},
		{
			name:    "missing table",
			changes: &db.Changes{RenameTables: []*db.RenameItem{table("missing", "new")}},
			err:     "table missing not found",
		},
		{
			name:    "missing table of a column",
			changes: &db.Changes{RenameFields: []*db.RenameItem{field("missing", "name", "new")}},
			err:     "table missing not found",
		},
		{
			name:    "missing column",
			changes: &db.Changes{RenameFields: []*db.RenameItem{field("users", "missing", "new")}},
			err:     "column users.missing not found",
		},
		{
			name:    "already renamed",
			changes: &db.Changes{RenameFields: []*db.RenameItem{field("users", "missing", "name")}},
		},
		{
			// The columns are looked up in the table with the old name.
			name: "columns before tables",
			changes: &db.Changes{
				RenameTables: []*db.RenameItem{table("users", "members")},
				RenameFields: []*db.RenameItem{field("users", "name", "title")},
			},
			expected: []string{
				"ALTER TABLE `users` RENAME COLUMN `name` TO `title`",
				"ALTER TABLE `users` RENAME TO `members`",
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan, err := planRenames(ctx, driver, tt.changes)
			if tt.err != "" {
				assert.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			if tt.expected == nil {
				assert.Nil(t, plan)
				return
			}
			statements := []string{}
			for _, change := range plan.Changes {
				statements = append(statements, change.Cmd)
			}
			assert.Equal(t, tt.expected, statements)
		})
	}

	require.NoError(t, client.Close())
	_, err = planRenames(ctx, driver, &db.Changes{RenameTables: []*db.RenameItem{table("users", "members")}})
	assert.Error(t, err)
}
