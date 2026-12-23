package schema

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The schemas of plugins are created once, but used by the builder of each reload.
func TestSystemSchemaValuesAreNotShared(t *testing.T) {
	product := &Schema{
		Name: "product", Namespace: "products", LabelFieldName: "name",
		Fields: []*Field{{Name: "name", Type: TypeString}},
	}
	product.MarkAsSystem()
	dir := t.TempDir()
	custom := filepath.Join(dir, "product.json")
	require.NoError(t, os.WriteFile(custom, []byte(`{
		"name": "product", "namespace": "products", "label_field": "name",
		"fields": [{"name": "color", "type": "string", "label": "Color"}]
	}`), 0600))

	first, err := NewBuilderFromDir(dir, product)
	require.NoError(t, err)
	before, err := first.Schema("product")
	require.NoError(t, err)
	assert.True(t, before.HasField("color"))
	assert.Len(t, product.Fields, 1)

	require.NoError(t, os.Remove(custom))
	second, err := NewBuilderFromDir(dir, product)
	require.NoError(t, err)
	after, err := second.Schema("product")
	require.NoError(t, err)
	assert.False(t, after.HasField("color"))
	assert.True(t, before.HasField("color"))
	assert.Equal(t, []string{"id", "name", "created_at", "updated_at", "deleted_at"}, after.dbColumns)
}
