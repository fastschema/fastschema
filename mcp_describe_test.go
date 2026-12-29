package fastschema_test

import (
	"encoding/json"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The getter $undefined hides a field from every answer of the REST API.
const mcpVaultSchema = `{
	"name": "vault", "namespace": "vaults", "label_field": "pin",
	"fields": [
		{"type": "string", "name": "name", "label": "Name", "size": 60, "validation": {"max_length": 50}},
		{"type": "string", "name": "pin", "label": "Internal pin", "unique": true, "default": "secret-default",
			"getter": "$undefined", "validation": {"max_length": 40}},
		{"type": "enum", "name": "level", "label": "Level", "optional": true, "default": "low",
			"enums": [{"value": "low", "label": "Low"}, {"value": "high", "label": "High"}]},
		{"type": "enum", "name": "origin", "label": "Origin", "optional": true, "immutable": true, "getter": "$undefined",
			"enums": [{"value": "internal", "label": "Only for us"}]},
		{"type": "relation", "name": "holder", "label": "Holder", "optional": true, "getter": "$undefined",
			"relation": {"schema": "post", "field": "vaults", "type": "o2m", "owner": false, "optional": true}},
		{"type": "file", "name": "scan", "label": "Scan", "optional": true},
		{"type": "relation", "name": "login", "label": "Login", "optional": true,
			"relation": {"schema": "session", "field": "vaults", "type": "o2m", "owner": false, "optional": true}}
	]
}`

func (a *apiKeyApp) createVaultSchema() {
	a.t.Helper()
	resp := a.send("POST", "/api/schema", a.root, json.RawMessage(mcpVaultSchema))
	require.Equal(a.t, 200, resp.status, resp.body)
}

// describe returns the fields of a schema by name, and the complete answer.
func (a *apiKeyApp) describe(key, schemaName string) (fields map[string]map[string]any, answer mcpToolResult) {
	a.t.Helper()
	answer = a.tool(key, "describe_schema", map[string]any{"schema": schemaName})
	require.False(a.t, answer.IsError, answer.Text)
	fields = map[string]map[string]any{}
	for _, field := range answer.get("fields").([]any) {
		field := field.(map[string]any)
		fields[field["name"].(string)] = field
	}

	return fields, answer
}

func TestMCPDescribesNoMoreThanREST(t *testing.T) {
	a := newMCPApp(t)
	a.createVaultSchema()
	name := map[string]any{
		"name": "name", "label": "Name", "type": "string", "required": true, "size": 60.0,
		"validation": map[string]any{"max_length": 50.0},
	}
	level := map[string]any{
		"name": "level", "label": "Level", "type": "enum", "default": "low", "enums": []any{
			map[string]any{"value": "low", "label": "Low"}, map[string]any{"value": "high", "label": "High"},
		},
	}
	pin := map[string]any{
		"name": "pin", "label": "Internal pin", "type": "string", "unique": true, "validation": map[string]any{"max_length": 40.0},
	}
	holder := map[string]any{
		"name": "holder", "label": "Holder", "type": "relation", "relation": map[string]any{"type": "o2m", "many": false},
	}
	origin := map[string]any{
		"name": "origin", "label": "Origin", "type": "enum", "immutable": true,
		"enums": []any{map[string]any{"value": "internal", "label": "Only for us"}},
	}

	for test, tt := range map[string]struct {
		resources  []string
		fields     map[string]map[string]any // nil if the field is left out
		labelField any
	}{
		"list":   {[]string{"list"}, map[string]map[string]any{"name": name, "level": level, "pin": nil, "origin": nil, "holder": nil}, nil},
		"detail": {[]string{"detail"}, map[string]map[string]any{"name": name, "level": level, "pin": nil, "origin": nil, "holder": nil}, nil},
		"delete": {[]string{"delete"}, map[string]map[string]any{
			"name": {"name": "name", "type": "string"}, "level": {"name": "level", "type": "enum"},
			"pin": nil, "origin": nil, "holder": nil, "scan": nil, "login": nil,
		}, nil},
		"create": {[]string{"create"}, map[string]map[string]any{"name": name, "level": level, "pin": pin, "origin": origin, "holder": holder}, "pin"},
		"update": {[]string{"update"}, map[string]map[string]any{
			"name": name, "level": level, "pin": pin, "origin": {"name": "origin", "type": "enum"}, "holder": holder,
		}, "pin"},
		"list and update": {[]string{"list", "update"}, map[string]map[string]any{
			"name": name, "level": level, "pin": pin, "origin": {"name": "origin", "type": "enum"}, "holder": holder,
		}, "pin"},
		"all": {[]string{"*"}, map[string]map[string]any{"name": name, "level": level, "pin": pin, "origin": origin, "holder": holder}, "pin"},
	} {
		t.Run(test, func(t *testing.T) {
			resources := []string{}
			for _, action := range tt.resources {
				resources = append(resources, "api.content.vault."+action)
			}
			key, _ := a.mcpKey(test, resources...)
			fields, answer := a.describe(key, "vault")
			for name, field := range tt.fields {
				assert.Equal(t, field, fields[name], name)
			}
			assert.NotContains(t, answer.Text, "secret-default")
			assert.Equal(t, tt.labelField, answer.get("label_field"))
			assert.Equal(t, tt.labelField, a.tool(key, "list_schemas", nil).get("schemas", 0, "label_field"))
			if tt.labelField == nil {
				assert.NotContains(t, answer.Text, "pin")
			}
		})
	}
}

// TestMCPDescribesSystemFields checks that a relation is only described to a key that could
// select it or change it, and the password of a user to nobody.
func TestMCPDescribesSystemFields(t *testing.T) {
	a := newMCPApp(t)
	a.createVaultSchema()
	for _, target := range []struct{ field, schema string }{{"scan", "file"}, {"login", "session"}} {
		reader, _ := a.mcpKey("reader of "+target.schema, "api.content.vault.list", "api.content."+target.schema+".list")
		writer, _ := a.mcpKey("writer of "+target.schema, "api.content.vault.create")
		both, _ := a.mcpKey("both of "+target.schema, "api.content.vault.*", "api.content."+target.schema+".*")

		rest := a.send("GET", "/api/content/vault?select="+target.field, reader, nil)
		fields, _ := a.describe(reader, "vault")
		assert.Equal(t, rest.status == 200, fields[target.field] != nil, "%s %d", target.field, rest.status)
		fields, _ = a.describe(writer, "vault")
		assert.Equal(t, map[string]any{"type": "o2m", "many": false}, fields[target.field]["relation"], "it cannot be read")
		fields, _ = a.describe(both, "vault")
		schemaName, _ := fields[target.field]["relation"].(map[string]any)["schema"].(string)
		assert.Equal(t, rest.status == 200, schemaName != "", target.field)
	}

	users, _ := a.mcpKey("users", "api.content.user.*")
	fields, answer := a.describe(users, "user")
	assert.Contains(t, fields, "username")
	assert.NotContains(t, answer.Text, "password", "it cannot be set either")

	files, _ := a.mcpKey("files", "api.content.file.list")
	fields, _ = a.describe(files, "file")
	assert.Contains(t, fields, "path")
	for _, relation := range []string{"owner", "users", "vault_scan"} {
		assert.NotContains(t, fields, relation)
	}
}

func TestMCPRuleOfARole(t *testing.T) {
	a := newMCPApp(t)
	role, err := db.Create[*fs.Role](t.Context(), a.DB(), entity.New().Set("name", "ruled").Set("rule", `$context.Arg("limit") == "5"`))
	require.NoError(t, err)
	a.allow(role, "api.content.post.list", "allow")
	require.NoError(t, a.UpdateCache(t.Context()))
	key, _ := a.createKey(role)
	assert.Equal(t, []any{"list_records"}, a.tool(key, "list_schemas", nil).get("schemas", 0, "conditional"))
	assert.False(t, a.tool(key, "list_records", map[string]any{"schema": "post", "limit": 5}).IsError)
	assert.Equal(t, 403, a.tool(key, "list_records", map[string]any{"schema": "post", "limit": 6}).Status)
}
