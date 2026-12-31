package fastschema_test

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Fastschema changes a field that has the name of a timestamp or of the column of a relation,
// but the schema file keeps what was declared.
func TestDeclaredFieldsStayInTheFile(t *testing.T) {
	type object = map[string]any
	app, login, sendJSON, _ := newSchemaManagers(t, fs.SchemaStoreFiles)
	root := login("boss", true)
	declared := []object{
		{"type": "string", "name": "tag_id", "label": "The tag", "optional": true, "sortable": true, "size": 40.0, "getter": "$undefined"},
		{"type": "time", "name": "created_at", "label": "Made", "getter": "$undefined"},
		{"type": "time", "name": "deleted_at", "label": "Gone", "optional": true, "getter": "$undefined"},
	}
	schema := func(name string, fields ...object) object {
		return object{"name": name, "namespace": name + "s", "label_field": "title", "fields": append([]object{
			{"type": "string", "name": "title", "label": "Title"},
		}, fields...)}
	}
	tag := object{"type": "relation", "name": "tag", "label": "Tag", "optional": true, "relation": object{
		"schema": "tag", "field": "docs", "type": "o2m", "optional": true,
	}}
	check := func(step string) {
		t.Helper()
		var content struct{ Fields []object }
		require.NoError(t, json.Unmarshal(utils.Must(os.ReadFile(app.SchemaBuilder().SchemaFile("doc"))), &content))
		for _, want := range declared {
			index := slices.IndexFunc(content.Fields, func(f object) bool { return f["name"] == want["name"] })
			require.GreaterOrEqual(t, index, 0, "%s: %s", step, want["name"])
			assert.Equal(t, want, content.Fields[index], step)
			assert.Equal(t, "$undefined", utils.Must(app.SchemaBuilder().Schema("doc")).Field(want["name"].(string)).Getter, step)
		}
	}
	update := func(name string, s any) {
		t.Helper()
		resp := sendJSON(root, http.MethodPut, "schema/"+name, object{"schema": s})
		require.Equal(t, 200, resp.Code, resp.Body.String())
	}

	require.Equal(t, 200, sendJSON(root, http.MethodPost, "schema", schema("tag")).Code)
	require.Equal(t, 200, sendJSON(root, http.MethodPost, "schema", schema("doc", append(declared, tag)...)).Code)
	check("create")
	update("doc", schema("doc", append(declared, tag, object{"type": "string", "name": "more", "label": "More", "optional": true})...))
	check("update with the declaration")
	for range 2 {
		update("doc", utils.Must(app.SchemaBuilder().Schema("doc")))
		check("update with the result of the API")
	}
	update("tag", utils.Must(app.SchemaBuilder().Schema("tag")))
	check("update of the target")
	page := object{"type": "relation", "name": "doc", "label": "Doc", "optional": true, "relation": object{
		"schema": "doc", "field": "pages", "type": "o2m", "optional": true,
	}}
	resp := sendJSON(root, http.MethodPost, "schema", schema("page", page))
	require.Equal(t, 200, resp.Code, resp.Body.String())
	check("another schema with a relation")
}
