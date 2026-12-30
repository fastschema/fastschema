package entdbadapter

import (
	"context"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlanRenames(t *testing.T) {
	ctx := context.Background()
	client, err := NewTestClient(t.TempDir(), createSchemaBuilder())
	require.NoError(t, err)
	adapter := client.(*Adapter)
	managed := &managedObjects{
		config: &db.Config{Logger: logger.CreateMockLogger(true)}, atlas: utils.Must(getAtlasMigrateDriver(adapter.Dialect(), adapter.DB())),
	}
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
			plan, err := renameChanges(ctx, managed, tt.changes)
			if tt.err != "" {
				assert.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			if tt.expected == nil {
				assert.Empty(t, plan)
				return
			}
			planned, err := planChanges(ctx, managed.atlas, plan)
			require.NoError(t, err)
			statements := []string{}
			for _, change := range planned.Changes {
				statements = append(statements, change.Cmd)
			}
			assert.Equal(t, tt.expected, statements)
		})
	}

	require.NoError(t, client.Close())
	_, err = renameChanges(ctx, managed, &db.Changes{RenameTables: []*db.RenameItem{table("users", "members")}})
	assert.Error(t, err)
}

func TestOrderRenames(t *testing.T) {
	for _, tt := range []struct{ name, fields, expected, tables string }{
		{name: "nothing"},
		{name: "no chain", fields: "a>b c>d", expected: "a>b c>d", tables: "a>b c>d"},
		{name: "chain", fields: "b>c a>b", expected: "b>c a>b", tables: "b>c a>b"},
		{name: "chain backwards", fields: "a>b b>c c>d", expected: "c>d b>c a>b", tables: "c>d b>c a>b"},
		{name: "exchange", fields: "a>b b>a", expected: "b>b__renaming_1 a>b b__renaming_1>a", tables: "a>b b>a"},
		{
			name: "circle and chain", fields: "a>b b>c x>y c>a y>z",
			expected: "y>z x>y b>b__renaming_1 a>b c>a b__renaming_1>c", tables: "y>z x>y a>b b>c c>a",
		},
		{name: "the same name", fields: "a>a b>a a>a", expected: "a>a b>a a>a", tables: "a>a b>a a>a"},
		{name: "twice", fields: "a>b a>b", expected: "a>b a>b", tables: "a>b a>b"},
		{name: "two to one name of an exchange", fields: "x>a a>b b>a", expected: "a>a__renaming_1 x>a b>a a__renaming_1>b", tables: "x>a a>b b>a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			changes := &db.Changes{RenameTables: renames(tt.fields), RenameFields: renames(tt.fields)}
			sorted := orderRenames(changes)
			assert.Equal(t, renames(tt.expected), sorted.RenameFields)
			assert.Equal(t, renames(tt.tables), sorted.RenameTables)
			assert.Equal(t, renames(tt.fields), changes.RenameFields, "the request is stored as it is")
		})
	}
}

func renames(text string) []*db.RenameItem {
	items := []*db.RenameItem{}
	for _, item := range strings.Fields(text) {
		from, to, _ := strings.Cut(item, ">")
		items = append(items, &db.RenameItem{From: from, To: to})
	}
	return items
}

func TestColumnOfAnotherExchange(t *testing.T) {
	client, err := NewTestClient(t.TempDir(), createSchemaBuilder())
	require.NoError(t, err)
	defer client.Close()
	_, err = client.DB().Exec("CREATE TABLE n (a, b, b__renaming_1)")
	require.NoError(t, err)
	managed := &managedObjects{atlas: utils.Must(getAtlasMigrateDriver(client.Dialect(), client.DB()))}
	changes := &db.Changes{RenameFields: []*db.RenameItem{{SchemaNamespace: "n", From: "a", To: "b"}, {SchemaNamespace: "n", From: "b", To: "a"}}}
	_, err = renameChanges(t.Context(), managed, orderRenames(changes))
	assert.ErrorContains(t, err, "is left over from another change")

	// A field can have such a name. This request is sent again.
	changes = &db.Changes{RenameFields: []*db.RenameItem{{SchemaNamespace: "n", From: "x", To: "b__renaming_1"}}}
	_, err = renameChanges(t.Context(), managed, orderRenames(changes))
	assert.NoError(t, err)
}
