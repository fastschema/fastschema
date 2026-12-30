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
func TestOnlyRootChangesSetters(t *testing.T) { withBothStores(t, testOnlyRootChangesSetters) }

func testOnlyRootChangesSetters(t *testing.T, store string) {
	type object = map[string]any
	const expression = `$args.Exist ? $args.Value : "none"`

	app, login, sendJSON, importFile := newSchemaManagers(t, store)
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
		"create with a setter":   sendJSON(manager, http.MethodPost, "schema", schema("other", setter)),
		"create with a getter":   sendJSON(manager, http.MethodPost, "schema", schema("other", getter)),
		"import with a setter":   importFile(manager, schema("other", setter)),
		"import with a getter":   importFile(manager, schema("other", getter)),
		"add a setter":           sendJSON(manager, http.MethodPut, "schema/plain", update("plain", setter)),
		"add a getter":           sendJSON(manager, http.MethodPut, "schema/plain", update("plain", getter)),
		"change a setter":        sendJSON(manager, http.MethodPut, "schema/coded", update("coded", object{"setter": `"a"`})),
		"remove a setter":        sendJSON(manager, http.MethodPut, "schema/coded", update("coded", none)),
		"rename and remove":      sendJSON(manager, http.MethodPut, "schema/coded", update("coded", renamed, rename)),
		"rename and add":         sendJSON(manager, http.MethodPut, "schema/plain", update("plain", renamedWithSetter, rename)),
		"rename with setter":     sendJSON(manager, http.MethodPut, "schema/coded", update("coded", renamedWithSetter, rename)),
		"rename only the column": sendJSON(manager, http.MethodPut, "schema/coded", update("coded", setter, rename)),
		"delete with a setter":   sendJSON(manager, http.MethodDelete, "schema/coded", nil),
		"new field with setter":  sendJSON(manager, http.MethodPut, "schema/coded", update("coded", renamedWithSetter)),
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
		{"root renames a field with its setter", func() *httptest.ResponseRecorder {
			return sendJSON(root, http.MethodPut, "schema/coded", update("coded", renamedWithSetter, rename))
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

func withBothStores(t *testing.T, test func(t *testing.T, store string)) {
	for _, store := range []string{fs.SchemaStoreFiles, fs.SchemaStoreDatabase} {
		t.Run(store, func(t *testing.T) { test(t, store) })
	}
}

// newSchemaManagers returns an app, and functions to log in as a user who may manage
// schemas and content, and to send requests.
func newSchemaManagers(t *testing.T, store string) (
	_ *fastschema.App,
	login func(name string, root bool) string,
	sendJSON func(token, method, path string, body any) *httptest.ResponseRecorder,
	importFile func(token string, data any) *httptest.ResponseRecorder,
) {
	t.Helper()
	clearEnvs(t)
	app, err := fastschema.New(&fs.Config{
		Dir: tempDir(t), HideResourcesInfo: true, Logger: logger.CreateMockLogger(true),
		SchemaConfig: &fs.SchemaConfig{Store: store},
	})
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
	sendJSON = func(token, method, path string, body any) *httptest.ResponseRecorder {
		return send(token, method, path, "application/json", utils.Must(json.Marshal(body)))
	}
	login = func(name string, root bool) string {
		ctx := context.Background()
		role := utils.Must(db.Create[*fs.Role](ctx, app.DB(), fs.Map{"name": name, "root": root}))
		for _, resource := range []string{"api.schema.*", "api.content.*"} {
			utils.Must(db.Create[*fs.Permission](ctx, app.DB(), fs.Map{
				"resource": resource, "value": "allow", "role_id": role.ID,
			}))
		}
		utils.Must(db.Create[*fs.User](ctx, app.DB(), fs.Map{
			"username": name, "email": name + "@site.local", "password": "secret123", "provider": "local", "active": true,
			"roles": []*entity.Entity{entity.New(role.ID)},
		}))
		resp := sendJSON("", http.MethodPost, "auth/local/login", map[string]any{"login": name, "password": "secret123"})
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
		var result struct{ Data struct{ Token string } }
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &result))
		return result.Data.Token
	}
	importFile = func(token string, data any) *httptest.ResponseRecorder {
		body := &bytes.Buffer{}
		form := multipart.NewWriter(body)
		_, err := io.WriteString(utils.Must(form.CreateFormFile("file", "a.json")), string(utils.Must(json.Marshal(data))))
		require.NoError(t, err)
		require.NoError(t, form.Close())
		return send(token, http.MethodPost, "schema/import", form.FormDataContentType(), body.Bytes())
	}

	return app, login, sendJSON, importFile
}

// Getters and permissions belong to a schema, so its table must not be readable with
// another one.
func TestOnlyRootSharesTables(t *testing.T) { withBothStores(t, testOnlyRootSharesTables) }

func testOnlyRootSharesTables(t *testing.T, store string) {
	type object = map[string]any
	app, login, sendJSON, importFile := newSchemaManagers(t, store)
	root, manager := login("boss", true), login("manager", false)

	field := func(name string) object {
		return object{"type": "string", "name": name, "label": name, "optional": true}
	}
	probe := func(table string, fields ...object) object {
		return object{
			"name": "probe", "namespace": table, "label_field": "username",
			"fields": append([]object{field("username"), field("password")}, fields...),
		}
	}
	userSchema := func() object {
		var result struct{ Data object }
		require.NoError(t, json.Unmarshal(sendJSON(root, http.MethodGet, "schema/user", nil).Body.Bytes(), &result))
		return result.Data
	}
	withField := func(s object, field object) object {
		s["fields"] = append(s["fields"].([]any), field)
		return s
	}
	refused := func(name string, resp *httptest.ResponseRecorder) {
		t.Helper()
		assert.Equal(t, http.StatusForbidden, resp.Code, "%s: %s", name, resp.Body.String())
	}

	for _, table := range []string{"users", "Users", "roles_users", db.ManagedObjectsTable} {
		refused("create "+table, sendJSON(manager, http.MethodPost, "schema", probe(table)))
		refused("import "+table, importFile(manager, probe(table)))
	}
	_, err := app.SchemaBuilder().Schema("probe")
	assert.Error(t, err)

	require.Equal(t, 200, sendJSON(manager, http.MethodPost, "schema", probe("probes")).Code)
	refused("change the table", sendJSON(manager, http.MethodPut, "schema/probe", object{"schema": probe("users")}))
	refused("rename another table", sendJSON(manager, http.MethodPut, "schema/probe", object{
		"schema": probe("probes"), "rename_tables": []object{{"type": "table", "from": "users", "to": "other"}},
	}))
	refused("relation with the column of a getter", sendJSON(manager, http.MethodPut, "schema/probe", object{
		"schema": probe("probes", object{"type": "relation", "name": "user", "label": "User", "optional": true, "relation": object{
			"schema": "user", "field": "probes", "type": "o2m", "optional": true, "target_column": "password",
		}}),
	}))
	refused("rename the column of a getter", sendJSON(manager, http.MethodPut, "schema/user", object{
		"schema": withField(userSchema(), field("pw")), "rename_fields": []object{{"from": "password", "to": "pw"}},
	}))
	refused("other case of a field with a getter", sendJSON(manager, http.MethodPut, "schema/user", object{
		"schema": withField(userSchema(), field("Password")),
	}))

	for _, tt := range []struct {
		name, token, path string
		body              object
	}{
		{"free table", manager, "schema/probe", object{"schema": probe("samples")}},
		{"new field of the users", manager, "schema/user", object{"schema": withField(userSchema(), field("nickname"))}},
	} {
		resp := sendJSON(tt.token, http.MethodPut, tt.path, tt.body)
		assert.Equal(t, http.StatusOK, resp.Code, "%s: %s", tt.name, resp.Body.String())
	}
	assert.Equal(t, http.StatusOK, sendJSON(manager, http.MethodDelete, "schema/probe", nil).Code)

	resp := sendJSON(root, http.MethodPost, "schema", probe("users"))
	assert.Equal(t, http.StatusOK, resp.Code, "root: %s", resp.Body.String())
}

// The table of a schema must not be handled like the junction table of a relation.
func TestJunctionTableWithTheNameOfASchema(t *testing.T) {
	withBothStores(t, testJunctionTableWithTheNameOfASchema)
}

func testJunctionTableWithTheNameOfASchema(t *testing.T, store string) {
	type object = map[string]any
	app, login, sendJSON, importFile := newSchemaManagers(t, store)
	root := login("boss", true)
	count := func() int {
		return utils.Must(db.Builder[*fs.Permission](app.DB()).Count(t.Context()))
	}
	schema := func(name string, fields ...object) object {
		return object{"name": name, "namespace": name + "s", "label_field": "name", "fields": append([]object{
			{"type": "string", "name": "name", "label": "Name"},
		}, fields...)}
	}
	tags := object{"type": "relation", "name": "tags", "label": "Tags", "optional": true, "relation": object{
		"schema": "tag", "field": "posts", "type": "m2m", "owner": true, "optional": true, "junction_table": "permission",
	}}
	require.Equal(t, 200, sendJSON(root, http.MethodPost, "schema", schema("tag")).Code)
	require.Equal(t, 200, sendJSON(root, http.MethodPost, "schema", schema("post")).Code)
	before := count()
	require.NotZero(t, before)

	update := object{"schema": schema("post", tags)}
	for name, resp := range map[string]*httptest.ResponseRecorder{
		"create":                 sendJSON(root, http.MethodPost, "schema", schema("article", tags)),
		"import":                 importFile(root, schema("article", tags)),
		"update":                 sendJSON(root, http.MethodPut, "schema/post", update),
		"schema like a junction": sendJSON(root, http.MethodPost, "schema", schema("roles_users")),
	} {
		assert.Equal(t, http.StatusBadRequest, resp.Code, "%s: %s", name, resp.Body.String())
		assert.Contains(t, resp.Body.String(), "junction table", name)
	}

	assert.Equal(t, 200, sendJSON(root, http.MethodPut, "schema/post", object{"schema": schema("post")}).Code)
	assert.Equal(t, before, count())
}
