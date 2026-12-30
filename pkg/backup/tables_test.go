package backup

import (
	"slices"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Whoever adds a system schema has to decide what a backup does with it.
func TestEverySystemSchemaHasARule(t *testing.T) {
	names := []string{}
	for _, system := range append(slices.Clone(fs.SystemSchemaTypes), fs.Backup{}) {
		s, err := schema.CreateSchema(system)
		require.NoError(t, err)
		rule, ok := systemTables[s.Name]
		assert.True(t, ok, "add the schema %q to systemTables in tables.go: its rows are either in a backup, or there is a reason why not", s.Name)
		for column := range rule.reset {
			assert.True(t, s.HasField(column), "%s.%s", s.Name, column)
		}
		names = append(names, s.Name)
	}
	for name := range systemTables {
		assert.Contains(t, names, name, "the schema does not exist anymore")
	}
	for _, name := range []string{"session", fs.WebhookDeliverySchema, fs.SchemaVersionSchema, fs.BackupSchema} {
		assert.NotEmpty(t, systemTables[name].leftOut, name)
	}
}

func table(name, schemaName string, fields ...string) *entdbadapter.StoredTable {
	t := &entdbadapter.StoredTable{Name: name, Schema: schemaName}
	for _, field := range fields {
		t.Fields = append(t.Fields, &schema.Field{Name: field, Type: schema.TypeInt})
	}
	return t
}

func TestChooseTables(t *testing.T) {
	sources, leftOut := chooseTables([]*entdbadapter.StoredTable{
		table("posts", "post"), table("sessions", "session"), table("_plugin_jobs", fs.PluginJobSchema),
	})
	require.Len(t, sources, 2)
	assert.Equal(t, "posts", sources[0].table.Name)
	assert.Equal(t, map[string]any{"lease": "", "lease_until": int64(0)}, sources[1].reset)
	require.Len(t, leftOut, 1)
	assert.Equal(t, "sessions", leftOut[0].Table)
	assert.Contains(t, leftOut[0].Reason, "sign in again")
}

func TestCompareTables(t *testing.T) {
	existing := map[string]*databaseTable{
		"posts": {name: "Posts", engine: "InnoDB", columns: []string{"ID", "title", "title_old_1"}},
		"other": {name: "other", engine: "MyISAM", columns: []string{"id"}}, "fastschema_managed_objects": {name: "fastschema_managed_objects"},
	}
	unknown, err := compareTables([]*entdbadapter.StoredTable{table("posts", "post", "id", "title")}, existing)
	require.NoError(t, err)
	assert.Equal(t, NotIncluded{Tables: []string{"other"}, Columns: []string{"posts.title_old_1"}}, unknown)

	_, err = compareTables([]*entdbadapter.StoredTable{table("posts", "post", "id", "body")}, existing)
	require.ErrorContains(t, err, "the column body of the table posts does not exist. Apply the pending migrations")
	_, err = compareTables([]*entdbadapter.StoredTable{table("tags", "tag", "id")}, existing)
	require.ErrorContains(t, err, "the table tags does not exist")
	_, err = compareTables([]*entdbadapter.StoredTable{table("other", "other", "id")}, existing)
	require.ErrorContains(t, err, "the engine MyISAM")
}
