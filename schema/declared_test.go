package schema

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDeclaredFields(t *testing.T) {
	const (
		tagID = `{"type": "string", "name": "tag_id", "label": "The tag", "size": 40, "sortable": true, "filterable": true,
			"default": "a", "setter": "$args.Value", "getter": "$undefined", "validation": {"max_length": 40}, "db": {"collation": "utf8mb4_bin"}}`
		createdAt = `{"type": "time", "name": "created_at", "label": "Made", "getter": "$undefined"}`
	)
	parse := func(content string) *Schema {
		s, err := NewSchemaFromJSON(content)
		require.NoError(t, err)
		return s
	}
	build := func(fields string) *Schema {
		builder, err := NewBuilderFromSchemas("", map[string]*Schema{
			"tag": parse(`{"name": "tag", "namespace": "tags", "label_field": "name", "fields": [{"type": "string", "name": "name", "label": "N"},
				{"type": "relation", "name": "docs", "label": "D", "relation": {"schema": "doc", "field": "tag", "type": "o2m", "owner": true}}]}`),
			"doc": parse(`{"name": "doc", "namespace": "docs", "label_field": "title", "fields": [{"type": "string", "name": "title", "label": "T"},` +
				fields + `{"type": "relation", "name": "tag", "label": "T", "relation": {"schema": "tag", "field": "docs", "type": "o2m"}}]}`),
		})
		require.NoError(t, err)
		doc, err := builder.Schema("doc")
		require.NoError(t, err)
		return doc
	}
	saved := func(s *Schema, name string) string {
		file := filepath.Join(t.TempDir(), "doc.json")
		require.NoError(t, s.SaveToFile(file))
		content, err := os.ReadFile(file)
		require.NoError(t, err)
		field := parse(string(content)).Field(name)
		if field == nil {
			return ""
		}
		data, err := json.Marshal(field)
		require.NoError(t, err)
		return string(data)
	}

	doc := build(tagID + "," + createdAt + ",")
	assert.Equal(t, TypeUUID, doc.Field("tag_id").Type, "the relation decides about the column")
	assert.True(t, doc.Field("tag_id").IsSystemField)
	for _, s := range []*Schema{doc, doc.Clone()} {
		assert.JSONEq(t, tagID, saved(s, "tag_id"))
		assert.JSONEq(t, createdAt, saved(s, "created_at"))
	}

	// A client sends back what it has read, with a change.
	updated := doc.Clone()
	for _, field := range updated.Fields {
		field.declared = nil
	}
	updated.Field("tag_id").Label = "Changed"
	for _, field := range updated.Fields {
		field.KeepDeclaration(doc.Field(field.Name))
	}
	assert.JSONEq(t, `{"type": "string", "name": "tag_id", "label": "Changed", "size": 40, "sortable": true, "filterable": true,
		"setter": "$args.Value", "getter": "$undefined", "validation": {"max_length": 40}, "db": {"collation": "utf8mb4_bin"}, "default": "a"}`, saved(updated, "tag_id"))
	assert.JSONEq(t, createdAt, saved(updated, "created_at"))
	assert.Empty(t, saved(updated, "id"))

	generated := build("")
	assert.Empty(t, saved(generated, "tag_id"))
	assert.Empty(t, saved(generated, "created_at"))

	doc.MarkAsSystem()
	assert.Empty(t, saved(doc, "tag_id"), "a schema of a plugin")
}
