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

// A renamed field or a relation can take over the column of another field. Those of fields
// with a getter are only for root users.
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
	for _, tt := range []struct {
		name string
		send func() *httptest.ResponseRecorder
	}{
		{"rename to the field", func() *httptest.ResponseRecorder {
			return update(manager, schema("doc", hidden("secret_id"), first), rename("nick", "secret_id"))
		}},
		{"rename to it in another case", func() *httptest.ResponseRecorder {
			return update(manager, schema("doc", hidden("secret_id"), first), rename("nick", "Secret_ID"))
		}},
		{"rename from it in another case", func() *httptest.ResponseRecorder {
			return update(manager, schema("doc", field("nick"), hidden("secret_id"), first), rename("Secret_ID", "open"))
		}},
		{"new relation", func() *httptest.ResponseRecorder {
			return update(manager, schema("doc", field("nick"), hidden("secret_id"), first, relation("secret", "docs", nil)))
		}},
		{"renamed relation", func() *httptest.ResponseRecorder {
			return update(manager, schema("doc", field("nick"), hidden("secret_id"), relation("secret", "firsts", nil)), rename("first", "secret"))
		}},
		{"relation from the other side", func() *httptest.ResponseRecorder {
			return update(manager, schema("doc", field("nick"), hidden("secret_id"), first, relation("tags", "doc", owner)))
		}},
		{"create with such a relation", func() *httptest.ResponseRecorder {
			return sendJSON(manager, http.MethodPost, "schema", schema("page", relation("tags", "doc", owner)))
		}},
		{"import with such a relation", func() *httptest.ResponseRecorder {
			return importFile(manager, schema("page", relation("tags", "doc", owner)))
		}},
	} {
		resp := tt.send()
		assert.Equal(t, 403, resp.Code, "%s: %s", tt.name, resp.Body.String())
		assert.Equal(t, before, state(), "%s: nothing is changed", tt.name)
	}

	renamed := schema("doc", field("name"), hidden("secret_id"), first)
	resp := update(manager, renamed, rename("nick", "name"))
	assert.Equal(t, 403, resp.Code, "another field, which the getter can use: %s", resp.Body.String())
	resp = update(root, renamed, rename("nick", "name"))
	require.Equal(t, 200, resp.Code, resp.Body.String())
	resp = update(root, schema("doc", field("name"), hidden("secret_id"), first, relation("secret", "docs", nil)))
	require.Equal(t, 200, resp.Code, resp.Body.String())
	resp = update(manager, schema("doc", field("name"), field("more"), hidden("secret_id"), first, relation("secret", "docs", nil)))
	assert.Equal(t, 200, resp.Code, "a relation of before: %s", resp.Body.String())

	resp = update(manager, schema("doc", field("name"), field("more"), hidden("secret_id"), first, relation("open", "docs", nil)), rename("secret", "open"))
	assert.Equal(t, 403, resp.Code, "rename of the relation: %s", resp.Body.String())

	// Clients send back what they have read, with the names that were generated.
	read := func(name string) object {
		var content struct{ Data object }
		require.NoError(t, json.Unmarshal(sendJSON(manager, http.MethodGet, "schema/"+name, nil).Body.Bytes(), &content))
		return content.Data
	}
	for range 2 {
		resp = update(manager, read("doc"))
		assert.Equal(t, 200, resp.Code, "sent back: %s", resp.Body.String())
		assert.Equal(t, "$undefined", utils.Must(app.SchemaBuilder().Schema("doc")).Field("secret_id").Getter)
	}

	// The columns of a many-to-many relation are in its own table.
	links := object{"type": "relation", "name": "links", "label": "Links", "optional": true, "relation": object{
		"schema": "tag", "field": "linked", "type": "m2m", "optional": true, "source_column": "hidden_id",
	}}
	require.Equal(t, 200, sendJSON(root, http.MethodPost, "schema", schema("item", hidden("hidden_id"), links)).Code)
	item := read("item")
	resp = update(manager, item)
	assert.Equal(t, 200, resp.Code, "sent back: %s", resp.Body.String())
	fields := item["fields"].([]any)
	fields[slices.IndexFunc(fields, func(f any) bool { return f.(object)["name"] == "links" })].(object)["relation"].(object)["type"] = "o2m"
	resp = update(manager, item)
	assert.Equal(t, 403, resp.Code, "another type: %s", resp.Body.String())
}
