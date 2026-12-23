package entdbadapter

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The names of the tables and columns can be the same when they are joined.
func TestForeignKeyIndexNamesAreUnique(t *testing.T) {
	const id = `{"type": "uint64", "name": "id", "label": "ID", "db": {"key": "PRI", "increment": true}}`
	dir := t.TempDir()
	for name, content := range map[string]string{
		"team": `{"name": "team", "namespace": "team", "label_field": "name", "fields": [` + id + `,
			{"type": "string", "name": "name", "label": "Name"},
			{"type": "relation", "name": "member_role", "label": "R", "optional": true,
				"relation": {"schema": "grade", "field": "teams", "type": "o2m"}}]}`,
		"team_member": `{"name": "team_member", "namespace": "team_member", "label_field": "name", "fields": [` + id + `,
			{"type": "string", "name": "name", "label": "Name"},
			{"type": "relation", "name": "role", "label": "R", "optional": true,
				"relation": {"schema": "grade", "field": "members", "type": "o2m"}}]}`,
		"grade": `{"name": "grade", "namespace": "grades", "label_field": "name", "fields": [` + id + `,
			{"type": "string", "name": "name", "label": "Name"},
			{"type": "relation", "name": "teams", "label": "T", "optional": true,
				"relation": {"schema": "team", "field": "member_role", "type": "o2m", "owner": true}},
			{"type": "relation", "name": "members", "label": "M", "optional": true,
				"relation": {"schema": "team_member", "field": "role", "type": "o2m", "owner": true}}]}`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".json"), []byte(content), 0600))
	}

	client, err := NewClient(&db.Config{
		Driver: "sqlite", Name: filepath.Join(t.TempDir(), "test.db"), MigrationDir: t.TempDir(),
	}, utils.Must(schema.NewBuilderFromDir(dir, fs.SystemSchemaTypes...)))
	require.NoError(t, err)
	require.NoError(t, client.Close())

	long := strings.Repeat("x", 60)
	assert.Len(t, foreignKeyIndexName(long, "a"), maxTableNameLength)
	assert.NotEqual(t, foreignKeyIndexName(long, "a"), foreignKeyIndexName(long, "b"))
}
