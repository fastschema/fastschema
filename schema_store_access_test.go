package fastschema_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// No schema and no relation can use the tables of the migrations and of the stored schemas.
func TestTablesOfTheStore(t *testing.T) { withBothStores(t, testTablesOfTheStore) }

func testTablesOfTheStore(t *testing.T, store string) {
	type object = map[string]any
	_, login, sendJSON, importFile := newSchemaManagers(t, store)
	root, manager := login("boss", true), login("manager", false)
	schema := func(name, table string, fields ...object) object {
		return object{"name": name, "namespace": table, "label_field": "title", "fields": append([]object{
			{"type": "string", "name": "title", "label": "Title"},
		}, fields...)}
	}
	tags := func(more object) object {
		config := object{"schema": "tag", "field": "notes", "type": "m2m", "owner": true, "optional": true}
		for key, value := range more {
			config[key] = value
		}
		return object{"type": "relation", "name": "tags", "label": "Tags", "optional": true, "relation": config}
	}
	require.Equal(t, 200, sendJSON(root, http.MethodPost, "schema", schema("tag", "tags")).Code)
	require.Equal(t, 200, sendJSON(root, http.MethodPost, "schema", schema("note", "notes")).Code)

	for _, junction := range []object{
		{"junction_table": db.ManagedObjectsTable},
		{"junction_table": "FastSchema_managed_objects"},
		{"source_column": "fastschema", "target_column": "managed_objects"},
		{"junction_table": fs.SchemaVersionTable},
		{"source_column": "versions", "target_column": "_schema"},
	} {
		for user, token := range map[string]string{"root": root, "manager": manager} {
			for name, resp := range map[string]*httptest.ResponseRecorder{
				"create": sendJSON(token, http.MethodPost, "schema", schema("page", "pages", tags(junction))),
				"import": importFile(token, schema("page", "pages", tags(junction))),
				"update": sendJSON(token, http.MethodPut, "schema/note", object{"schema": schema("note", "notes", tags(junction))}),
			} {
				assert.Equal(t, 400, resp.Code, "%s by %s with %v: %s", name, user, junction, resp.Body.String())
			}
		}
	}

	for _, table := range []string{db.ManagedObjectsTable, fs.SchemaVersionTable, "_Schema_Versions"} {
		renames := []object{{"type": "table", "from": "notes", "to": table}}
		for name, resp := range map[string]*httptest.ResponseRecorder{
			"create": sendJSON(manager, http.MethodPost, "schema", schema("page", table)),
			"import": importFile(manager, schema("page", table)),
			"update": sendJSON(manager, http.MethodPut, "schema/note", object{"schema": schema("note", table)}),
			"rename": sendJSON(manager, http.MethodPut, "schema/note", object{"schema": schema("note", table), "rename_tables": renames}),
		} {
			assert.Contains(t, []int{400, 403}, resp.Code, "%s with %s: %s", name, table, resp.Body.String())
		}
	}
	assert.Equal(t, 200, sendJSON(manager, http.MethodPost, "schema", schema("page", "pages", tags(nil))).Code, "a free table")
}
