package fastschema_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Managing schemas can be delegated, but setters and getters are code that runs with
// the database.
func TestOnlyRootChangesSetters(t *testing.T) {
	type object = map[string]any
	const expression = `$args.Exist ? $args.Value : "none"`

	clearEnvs(t)
	app, err := fastschema.New(&fs.Config{Dir: tempDir(t), HideResourcesInfo: true, Logger: logger.CreateMockLogger(true)})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, app.Shutdown()) })
	handler, err := app.HTTPAdaptor()
	require.NoError(t, err)

	send := func(token, method, path, contentType string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/"+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp := httptest.NewRecorder()
		handler(resp, req)
		return resp
	}
	sendJSON := func(token, method, path string, body any) *httptest.ResponseRecorder {
		return send(token, method, path, "application/json", utils.Must(json.Marshal(body)))
	}
	login := func(name string, root bool) string {
		ctx := context.Background()
		role := utils.Must(db.Create[*fs.Role](ctx, app.DB(), fs.Map{"name": name, "root": root}))
		utils.Must(db.Create[*fs.Permission](ctx, app.DB(), fs.Map{
			"resource": "api.schema.*", "value": "allow", "role_id": role.ID,
		}))
		utils.Must(db.Create[*fs.User](ctx, app.DB(), fs.Map{
			"username": name, "email": name + "@site.local", "password": "secret123", "provider": "local", "active": true,
			"roles": []*entity.Entity{entity.New(role.ID)},
		}))
		resp := sendJSON("", http.MethodPost, "auth/local/login", object{"login": name, "password": "secret123"})
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
		var result struct{ Data struct{ Token string } }
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &result))
		return result.Data.Token
	}
	importFile := func(token string, data any) *httptest.ResponseRecorder {
		body := &bytes.Buffer{}
		form := multipart.NewWriter(body)
		_, err := io.WriteString(utils.Must(form.CreateFormFile("file", "a.json")), string(utils.Must(json.Marshal(data))))
		require.NoError(t, err)
		require.NoError(t, form.Close())
		return send(token, http.MethodPost, "schema/import", form.FormDataContentType(), body.Bytes())
	}
	schema := func(name string, title object) object {
		field := object{"type": "string", "name": "title", "label": "Title"}
		for key, value := range title {
			field[key] = value
		}
		return object{"name": name, "namespace": name + "s", "label_field": field["name"], "fields": []object{field}}
	}
	none, setter, getter := object{}, object{"setter": expression}, object{"getter": expression}

	root, manager := login("boss", true), login("manager", false)
	require.Equal(t, 200, sendJSON(root, http.MethodPost, "schema", schema("coded", setter)).Code)
	require.Equal(t, 200, sendJSON(root, http.MethodPost, "schema", schema("plain", none)).Code)

	update := func(name string, title object, renames ...object) object {
		return object{"schema": schema(name, title), "rename_fields": renames}
	}
	renamed := object{"name": "headline"}
	renamedWithSetter := object{"name": "headline", "setter": expression}
	rename := object{"from": "title", "to": "headline"}

	for name, resp := range map[string]*httptest.ResponseRecorder{
		"create with a setter":  sendJSON(manager, http.MethodPost, "schema", schema("other", setter)),
		"create with a getter":  sendJSON(manager, http.MethodPost, "schema", schema("other", getter)),
		"import with a setter":  importFile(manager, schema("other", setter)),
		"import with a getter":  importFile(manager, schema("other", getter)),
		"add a setter":          sendJSON(manager, http.MethodPut, "schema/plain", update("plain", setter)),
		"add a getter":          sendJSON(manager, http.MethodPut, "schema/plain", update("plain", getter)),
		"change a setter":       sendJSON(manager, http.MethodPut, "schema/coded", update("coded", object{"setter": `"a"`})),
		"remove a setter":       sendJSON(manager, http.MethodPut, "schema/coded", update("coded", none)),
		"rename and remove":     sendJSON(manager, http.MethodPut, "schema/coded", update("coded", renamed, rename)),
		"rename and add":        sendJSON(manager, http.MethodPut, "schema/plain", update("plain", renamedWithSetter, rename)),
		"new field with setter": sendJSON(manager, http.MethodPut, "schema/coded", update("coded", renamedWithSetter)),
	} {
		assert.Equal(t, http.StatusForbidden, resp.Code, "%s: %s", name, resp.Body.String())
	}
	assert.Equal(t, expression, utils.Must(app.SchemaBuilder().Schema("coded")).Field("title").Setter)
	assert.Empty(t, utils.Must(app.SchemaBuilder().Schema("plain")).Field("title").Setter)

	for _, tt := range []struct {
		name string
		send func() *httptest.ResponseRecorder
	}{
		{"create", func() *httptest.ResponseRecorder {
			return sendJSON(manager, http.MethodPost, "schema", schema("new", none))
		}},
		{"import", func() *httptest.ResponseRecorder { return importFile(manager, schema("imported", none)) }},
		{"unchanged setter", func() *httptest.ResponseRecorder {
			return sendJSON(manager, http.MethodPut, "schema/coded", update("coded", object{"setter": expression, "label": "Name"}))
		}},
		{"renamed field with its setter", func() *httptest.ResponseRecorder {
			return sendJSON(manager, http.MethodPut, "schema/coded", update("coded", renamedWithSetter, rename))
		}},
		{"root changes", func() *httptest.ResponseRecorder {
			return sendJSON(root, http.MethodPut, "schema/plain", update("plain", getter))
		}},
		{"root imports", func() *httptest.ResponseRecorder { return importFile(root, schema("coded2", setter)) }},
	} {
		resp := tt.send()
		assert.Equal(t, http.StatusOK, resp.Code, "%s: %s", tt.name, resp.Body.String())
	}
	assert.Equal(t, expression, utils.Must(app.SchemaBuilder().Schema("coded")).Field("headline").Setter)
}
