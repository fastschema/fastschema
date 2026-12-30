package schema

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDeclaredForeignKey(t *testing.T) {
	const declared = `{"type": "string", "name": "tag_id", "label": "The tag", "size": 40, "sortable": true, "filterable": true,
		"default": "a", "setter": "$args.Value", "getter": "$undefined", "validation": {"max_length": 40}, "db": {"collation": "utf8mb4_bin"}}`
	parse := func(content string) *Schema {
		s, err := NewSchemaFromJSON(content)
		require.NoError(t, err)
		return s
	}
	build := func(field string) *Schema {
		builder, err := NewBuilderFromSchemas("", map[string]*Schema{
			"tag": parse(`{"name": "tag", "namespace": "tags", "label_field": "name", "fields": [{"type": "string", "name": "name", "label": "N"},
				{"type": "relation", "name": "docs", "label": "D", "relation": {"schema": "doc", "field": "tag", "type": "o2m", "owner": true}}]}`),
			"doc": parse(`{"name": "doc", "namespace": "docs", "label_field": "title", "fields": [{"type": "string", "name": "title", "label": "T"},` +
				field + `{"type": "relation", "name": "tag", "label": "T", "relation": {"schema": "tag", "field": "docs", "type": "o2m"}}]}`),
		})
		require.NoError(t, err)
		doc, err := builder.Schema("doc")
		require.NoError(t, err)
		return doc
	}
	saved := func(s *Schema) string {
		content, err := s.FileContent()
		require.NoError(t, err)
		field := parse(string(content)).Field("tag_id")
		if field == nil {
			return ""
		}
		data, err := json.Marshal(field)
		require.NoError(t, err)
		return string(data)
	}

	doc := build(declared + ",")
	assert.Equal(t, TypeUUID, doc.Field("tag_id").Type, "the relation decides about the column")
	assert.True(t, doc.Field("tag_id").IsSystemField)
	assert.JSONEq(t, declared, saved(doc))
	assert.JSONEq(t, declared, saved(doc.Clone()))
	assert.Empty(t, saved(build("")), "a generated column")
}
