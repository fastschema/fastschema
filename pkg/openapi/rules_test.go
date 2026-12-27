package openapi_test

import (
	"encoding/json"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/openapi"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
)

func TestFieldRules(t *testing.T) {
	oas := utils.Must(openapi.NewSpec(&openapi.OpenAPISpecConfig{Resources: fs.NewResourcesManager()}))
	oas.SchemaToOGenSchema(utils.Must(schema.NewSchemaFromJSON(`{"name": "item", "fields": [
		{"type": "string", "name": "name", "validation": {"min_length": 3, "max_length": 80, "pattern": "^[a-z-]+$", "not_empty": true}},
		{"type": "text", "name": "body", "validation": {"not_empty": true}},
		{"type": "float64", "name": "price", "validation": {"min": 0, "max": 10.5}},
		{"type": "uint64", "name": "count", "validation": {"min": -5, "max": 18446744073709551615}},
		{"type": "uint64", "name": "size", "validation": {"min": 5}},
		{"type": "string", "name": "note"}
	]}`)))
	properties := func(name string) string {
		return string(utils.Must(json.Marshal(oas.Schema(name))))
	}

	assert.JSONEq(t, `{"type": "object", "properties": {
		"name": {"type": "string", "minLength": 3, "maxLength": 80, "pattern": "^[a-z-]+$"},
		"body": {"type": "string", "minLength": 1},
		"price": {"type": "number", "format": "double", "minimum": 0, "maximum": 10.5},
		"count": {"type": "integer", "format": "int64", "minimum": 0, "maximum": 18446744073709551615},
		"size": {"type": "integer", "format": "int64", "minimum": 5},
		"note": {"type": "string"}
	}}`, properties("Schema.Item.Create"))
	assert.NotContains(t, properties("Schema.Item"), "axLength")
	assert.NotContains(t, properties("Schema.Item"), "maximum")
}
