package fastschema_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A column that is needed for a renamed field or a relation gets another name. Those of
// fields with a getter are only for root users.
func TestOnlyRootMovesColumnsOfGetters(t *testing.T) {
	withBothStores(t, testOnlyRootMovesColumnsOfGetters)
}

func testOnlyRootMovesColumnsOfGetters(t *testing.T, store string) {
	type object = map[string]any
	app, login, sendJSON, importFile := newSchemaManagers(t, store)
	root, manager := login("boss", true), login("manager", false)

	field := func(name string) object {
		return object{"type": "string", "name": name, "label": name, "optional": true}
	}
	hidden := func(name string) object {
		return object{"type": "uuid", "name": name, "label": name, "optional": true, "getter": "$undefined"}
	}
	relation := func(name, back string, more object) object {
		config := object{"schema": "tag", "field": back, "type": "o2m", "optional": true}
		for key, value := range more {
			config[key] = value
		}
		return object{"type": "relation", "name": name, "label": name, "optional": true, "relation": config}
	}
	schema := func(name string, fields ...object) object {
		return object{"name": name, "namespace": name + "s", "label_field": "title", "fields": append([]object{field("title")}, fields...)}
	}
	update := func(token string, s object, renames ...object) *httptest.ResponseRecorder {
		return sendJSON(token, http.MethodPut, "schema/"+s["name"].(string), object{"schema": s, "rename_fields": renames})
	}
	rename := func(from, to string) object { return object{"from": from, "to": to} }
	state := func() string {
		content := string(utils.Must(json.Marshal(app.SchemaBuilder().Schemas())))
		if store == fs.SchemaStoreDatabase {
			rows := utils.Must(db.Query[*entity.Entity](t.Context(), app.DB(), "SELECT version, state FROM "+fs.SchemaVersionTable))
			content += string(utils.Must(json.Marshal(rows)))
		}
		return content
	}

	require.Equal(t, 200, sendJSON(root, http.MethodPost, "schema", schema("tag", hidden("doc_id"))).Code)
	first := relation("first", "firsts", nil)
	require.Equal(t, 200, sendJSON(root, http.MethodPost, "schema", schema("doc", field("nick"), hidden("secret_id"), first)).Code)
	before := state()

	owner := object{"owner": true}
	for name, tt := range map[string]struct {
		resp   *httptest.ResponseRecorder
		status int
	}{
		"rename to the field":         {update(manager, schema("doc", hidden("secret_id"), first), rename("nick", "secret_id")), 403},
		"rename to it in other case":  {update(manager, schema("doc", hidden("secret_id"), first), rename("nick", "Secret_ID")), 403},
		"rename from it in that case": {update(manager, schema("doc", field("nick"), hidden("secret_id"), first), rename("Secret_ID", "open")), 403},
		"new relation":                {update(manager, schema("doc", field("nick"), hidden("secret_id"), first, relation("secret", "docs", nil))), 403},
		"renamed relation": {update(manager, schema("doc", field("nick"), hidden("secret_id"), relation("secret", "firsts", nil)),
			rename("first", "secret")), 403},
		"relation from the other side": {update(manager, schema("doc", field("nick"), hidden("secret_id"), first, relation("tags", "doc", owner))), 403},
		"create with such a relation":  {sendJSON(manager, http.MethodPost, "schema", schema("page", relation("tags", "doc", owner))), 403},
		"import with such a relation":  {importFile(manager, schema("page", relation("tags", "doc", owner))), 403},
	} {
		assert.Equal(t, tt.status, tt.resp.Code, "%s: %s", name, tt.resp.Body.String())
	}
	assert.Equal(t, before, state(), "nothing is changed")

	resp := update(manager, schema("doc", field("name"), hidden("secret_id"), first), rename("nick", "name"))
	assert.Equal(t, 200, resp.Code, "another field: %s", resp.Body.String())
	resp = update(root, schema("doc", field("name"), hidden("secret_id"), first, relation("secret", "docs", nil)))
	require.Equal(t, 200, resp.Code, resp.Body.String())
	resp = update(manager, schema("doc", field("name"), field("more"), hidden("secret_id"), first, relation("secret", "docs", nil)))
	assert.Equal(t, 200, resp.Code, "a relation of before: %s", resp.Body.String())

	// The columns of a many-to-many relation are in its own table.
	links := func(kind string) object {
		return object{"type": "relation", "name": "links", "label": "Links", "optional": true, "relation": object{
			"schema": "tag", "field": "linked", "type": kind, "optional": true, "source_column": "hidden_id",
		}}
	}
	require.Equal(t, 200, sendJSON(root, http.MethodPost, "schema", schema("item", hidden("hidden_id"), links("m2m"))).Code)
	var read struct{ Data object }
	require.NoError(t, json.Unmarshal(sendJSON(manager, http.MethodGet, "schema/item", nil).Body.Bytes(), &read))
	resp = update(manager, read.Data)
	assert.Equal(t, 200, resp.Code, "sent back: %s", resp.Body.String())
	fields := read.Data["fields"].([]any)
	fields[slices.IndexFunc(fields, func(f any) bool { return f.(object)["name"] == "links" })].(object)["relation"].(object)["type"] = "o2m"
	resp = update(manager, read.Data)
	assert.Equal(t, 403, resp.Code, "other type: %s", resp.Body.String())
}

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
