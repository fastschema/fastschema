package fastschema_test

import (
	"encoding/json"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMCPIsOffByDefault(t *testing.T) {
	a := newAPIKeyApp(t)
	key, _ := a.createKey(a.editor)
	for _, method := range []string{"POST", "GET", "DELETE"} {
		for _, token := range []string{"", key, a.root} {
			resp := a.send(method, "/api/mcp", token, map[string]any{}, mcpHeaders("tools/list", "")...)
			assert.Equal(t, 404, resp.status, resp.body)
			assert.Empty(t, resp.header.Get("WWW-Authenticate"))
		}
	}
	assert.NotContains(t, a.send("GET", "/api/config", a.root, nil).body, `"mcp"`)
	assert.NotContains(t, string(utils.Must(a.CreateOpenAPISpec())), "/mcp")
}

func TestMCPTools(t *testing.T) {
	a := newMCPApp(t)
	key, _ := a.mcpKey("writer", "api.content.post.*", "api.content.note.*")

	created := a.tool(key, "create_record", map[string]any{"schema": "post", "data": map[string]any{"title": "Hello"}})
	require.False(t, created.IsError, created.Text)
	id := created.get("record", "id")
	require.NotNil(t, id)
	assert.JSONEq(t, created.Text, string(utils.Must(json.Marshal(created.Structured))))

	got := a.tool(key, "get_record", map[string]any{"schema": "post", "id": id})
	require.False(t, got.IsError, got.Text)
	assert.Equal(t, "Hello", got.text("record", "title"))

	updated := a.tool(key, "update_record", map[string]any{"schema": "post", "id": id, "data": map[string]any{"title": "Changed"}})
	require.False(t, updated.IsError, updated.Text)
	listed := a.tool(key, "list_records", map[string]any{
		"schema": "post", "filter": map[string]any{"title": "Changed"}, "sort": "-title", "select": []string{"id", "title"}, "limit": 5,
	})
	require.False(t, listed.IsError, listed.Text)
	assert.InDelta(t, 1, listed.get("total"), 0)
	assert.Equal(t, map[string]any{"id": id, "title": "Changed"}, listed.get("items", 0))

	deleted := a.tool(key, "delete_record", map[string]any{"schema": "post", "id": id})
	require.False(t, deleted.IsError, deleted.Text)
	gone := a.tool(key, "get_record", map[string]any{"schema": "post", "id": id})
	assert.True(t, gone.IsError)
	assert.Equal(t, 404, gone.Status)
}

// TestMCPIsTheSameAsREST sends the same request in both ways.
func TestMCPIsTheSameAsREST(t *testing.T) {
	a := newMCPApp(t)
	post := a.send("POST", "/api/content/post", a.root, map[string]any{"title": "First", "author": "a"})
	require.Equal(t, 200, post.status, post.body)
	postID := post.get("id")
	for i := range 3 {
		resp := a.send("POST", "/api/content/note", a.root, map[string]any{
			"text": fmt.Sprintf("note %d", i), "code": fmt.Sprintf("c%d", i), "internal": "hidden value", "post": map[string]any{"id": postID},
		})
		require.Equal(t, 200, resp.status, resp.body)
	}

	keys := map[string]string{}
	keys["nothing"], _ = a.mcpKey("nothing")
	keys["reader"], _ = a.mcpKey("reader", "api.content.note.list", "api.content.note.detail")
	keys["writer"], _ = a.mcpKey("writer", "api.content.note.create", "api.content.note.update", "api.content.note.delete")
	keys["all"], _ = a.mcpKey("all", "api.content.*")
	ruled := a.createRole("ruled")
	a.allow(ruled, "api.content.note.list", `$context.Arg("filter") == '{"code":"c1"}'`)
	a.allow(ruled, "api.content.note.detail", `$context.Arg("id") == "1"`)
	a.allow(ruled, "api.content.note.create", `$context.Payload().Get("text") == "allowed"`)
	require.NoError(t, a.UpdateCache(t.Context()))
	keys["ruled"], _ = a.createKey(ruled)
	revoked, revokedID := a.createKey(a.editor)
	require.Equal(t, 200, a.send("DELETE", "/api/api-key/"+revokedID, a.root, nil).status)
	expired, expiredID := a.createKey(a.editor)
	a.setKey(expiredID, "expires_at", time.Now().Add(-time.Hour))
	keys["revoked"], keys["expired"] = revoked, expired

	type request struct {
		tool   string
		args   map[string]any
		method string
		path   string
		body   any
	}
	filter := func(value string) string { return "&filter=" + url.QueryEscape(value) }
	const limits = "?limit=10&page=1"
	requests := map[string]request{
		"list":            {"list_records", map[string]any{"schema": "note"}, "GET", "/api/content/note" + limits, nil},
		"filter":          {"list_records", map[string]any{"schema": "note", "filter": map[string]any{"code": "c1"}}, "GET", "/api/content/note" + limits + filter(`{"code":"c1"}`), nil},
		"unknown column":  {"list_records", map[string]any{"schema": "note", "filter": map[string]any{"nope": 1}}, "GET", "/api/content/note" + limits + filter(`{"nope":1}`), nil},
		"relation":        {"list_records", map[string]any{"schema": "note", "select": []string{"text", "post"}}, "GET", "/api/content/note" + limits + "&select=text,post", nil},
		"password filter": {"list_records", map[string]any{"schema": "user", "filter": map[string]any{"password": "x"}}, "GET", "/api/content/user" + limits + filter(`{"password":"x"}`), nil},
		"password sort":   {"list_records", map[string]any{"schema": "user", "sort": "password"}, "GET", "/api/content/user" + limits + "&sort=password", nil},
		"users":           {"list_records", map[string]any{"schema": "user", "sort": "username"}, "GET", "/api/content/user" + limits + "&sort=username", nil},
		"sessions":        {"list_records", map[string]any{"schema": "session"}, "GET", "/api/content/session" + limits, nil},
		"keys":            {"list_records", map[string]any{"schema": "_api_key"}, "GET", "/api/content/_api_key" + limits, nil},
		"no schema":       {"list_records", map[string]any{"schema": "nope"}, "GET", "/api/content/nope" + limits, nil},
		"get":             {"get_record", map[string]any{"schema": "note", "id": 1}, "GET", "/api/content/note/1", nil},
		"get other":       {"get_record", map[string]any{"schema": "note", "id": "2"}, "GET", "/api/content/note/2", nil},
		"get missing":     {"get_record", map[string]any{"schema": "note", "id": 99}, "GET", "/api/content/note/99", nil},
		"get no ID":       {"get_record", map[string]any{"schema": "note", "id": "abc"}, "GET", "/api/content/note/abc", nil},
		"create":          {"create_record", map[string]any{"schema": "note", "data": map[string]any{"text": "other"}}, "POST", "/api/content/note", map[string]any{"text": "other"}},
		"create allowed":  {"create_record", map[string]any{"schema": "note", "data": map[string]any{"text": "allowed"}}, "POST", "/api/content/note", map[string]any{"text": "allowed"}},
		"invalid":         {"create_record", map[string]any{"schema": "note", "data": map[string]any{"text": "far more than twenty characters"}}, "POST", "/api/content/note", map[string]any{"text": "far more than twenty characters"}},
		"duplicate":       {"create_record", map[string]any{"schema": "note", "data": map[string]any{"text": "a", "code": "c1"}}, "POST", "/api/content/note", map[string]any{"text": "a", "code": "c1"}},
		"expression":      {"update_record", map[string]any{"schema": "note", "id": 1, "data": map[string]any{"$expr": map[string]any{"text": "1"}}}, "PUT", "/api/content/note/1", map[string]any{"$expr": map[string]any{"text": "1"}}},
		"update":          {"update_record", map[string]any{"schema": "note", "id": 1, "data": map[string]any{"text": "changed"}}, "PUT", "/api/content/note/1", map[string]any{"text": "changed"}},
		"update missing":  {"update_record", map[string]any{"schema": "note", "id": 99, "data": map[string]any{"text": "changed"}}, "PUT", "/api/content/note/99", map[string]any{"text": "changed"}},
		"make root":       {"create_record", map[string]any{"schema": "role", "data": map[string]any{"name": "x", "root": true}}, "POST", "/api/content/role", map[string]any{"name": "x", "root": true}},
		"delete missing":  {"delete_record", map[string]any{"schema": "note", "id": 99}, "DELETE", "/api/content/note/99", nil},
	}

	statuses := map[int]int{}
	for keyName, key := range keys {
		for name, r := range requests {
			t.Run(keyName+"/"+name, func(t *testing.T) {
				rest := a.send(r.method, r.path, key, r.body)
				statuses[rest.status]++
				if keyName == "revoked" || keyName == "expired" {
					require.Equal(t, 401, rest.status)
					resp := a.mcp(key, "tools/call", map[string]any{"name": r.tool, "arguments": r.args})
					assert.Equal(t, 401, resp.status)
					assert.JSONEq(t, rest.body, resp.body)
					return
				}

				result := a.tool(key, r.tool, r.args)
				if rest.status != 200 {
					restError := struct{ Error json.RawMessage }{}
					require.NoError(t, json.Unmarshal([]byte(rest.body), &restError))
					require.True(t, result.IsError, result.Text)
					assert.Equal(t, rest.status, result.Status)
					assert.JSONEq(t, string(restError.Error), string(result.Error))
					return
				}

				require.False(t, result.IsError, result.Text)
				answer := result.Structured
				if r.tool != "list_records" {
					answer = result.get("record")
				}
				if r.method == "POST" { // Every new record has another ID.
					answer.(map[string]any)["id"] = rest.get("id")
				}
				assert.Equal(t, rest.data, answer)
				assert.NotContains(t, result.body, "hidden value")
			})
		}
	}
	for _, status := range []int{200, 400, 401, 403, 404, 422} {
		assert.NotZero(t, statuses[status], "no request with the status %d", status)
	}
}

func TestMCPListsOnlyUsableTools(t *testing.T) {
	a := newMCPApp(t)
	read := []string{"describe_schema", "get_record", "list_records", "list_schemas"}
	for name, tt := range map[string]struct {
		resources []string
		tools     []string
	}{
		"nothing":     {nil, []string{}},
		"other":       {[]string{"api.schema.*", "api.file.*", "api.role.*"}, []string{}},
		"unknown":     {[]string{"api.content.nope.list"}, []string{}},
		"reader":      {[]string{"api.content.post.list", "api.content.note.detail"}, read},
		"lister":      {[]string{"api.content.post.list"}, []string{"describe_schema", "list_records", "list_schemas"}},
		"bulk":        {[]string{"api.content.post.bulk-update", "api.content.post.bulk-delete"}, []string{}},
		"role writer": {[]string{"api.content.role.create", "api.content.permission.update"}, []string{}},
		"all": {[]string{"api.content.*"}, []string{
			"create_record", "delete_record", "describe_schema", "get_record", "list_records", "list_schemas", "update_record",
		}},
	} {
		key, role := a.mcpKey(name, tt.resources...)
		assert.ElementsMatch(t, tt.tools, a.toolNames(key), name)
		if name == "lister" {
			a.allow(role, "api.content.post.create", "allow")
			require.NoError(t, a.UpdateCache(t.Context()))
			assert.Contains(t, a.toolNames(key), "create_record", "a change of the role must count at once")
		}
	}
}

func TestMCPIsNotInTheOpenAPIDocument(t *testing.T) {
	a := newMCPApp(t)
	document := string(utils.Must(a.CreateOpenAPISpec()))
	assert.Contains(t, document, `"/api/content/post/"`)
	assert.NotContains(t, document, `"/api/mcp"`)
	key, _ := a.createKey(a.editor)
	assert.Len(t, a.toolNames(key), 7, "the route itself must stay")
}

// An app can have a resource with this name if the server is off.
func TestMCPNameIsFree(t *testing.T) {
	a := newAPIKeyApp(t, func(app *fastschema.App, _ *fs.Config) {
		if app != nil {
			app.API().Add(fs.Get("mcp", func(fs.Context, any) (string, error) { return "of the app", nil }))
		}
	})
	assert.Equal(t, "of the app", a.send("GET", "/api/mcp", a.root, nil).data)
	assert.Contains(t, string(utils.Must(json.Marshal(a.ResourcesList()))), `"api.mcp"`)
	assert.Contains(t, string(utils.Must(a.CreateOpenAPISpec())), `"/api/mcp"`)
}

func TestMCPTwoApps(t *testing.T) {
	first := newMCPApp(t)
	second := newMCPApp(t)
	keys := []string{}
	for i, a := range []*apiKeyApp{first, second} {
		key, _ := a.mcpKey("writer", "api.content.post.*")
		keys = append(keys, key)
		created := a.tool(key, "create_record", map[string]any{"schema": "post", "data": map[string]any{"title": fmt.Sprintf("app %d", i)}})
		require.False(t, created.IsError, created.Text)
	}
	for i, a := range []*apiKeyApp{first, second} {
		listed := a.tool(keys[i], "list_records", map[string]any{"schema": "post"})
		assert.InDelta(t, 1, listed.get("total"), 0)
		assert.Equal(t, fmt.Sprintf("app %d", i), listed.text("items", 0, "title"))
		assert.Equal(t, 401, a.mcp(keys[1-i], "tools/list", nil).status)
	}
}

func TestMCPFlagForTheDashboard(t *testing.T) {
	a := newMCPApp(t, func(app *fastschema.App, _ *fs.Config) {
		if app != nil {
		}
	})
	a.allow(a.editor, "api.config", "allow")
	require.NoError(t, a.UpdateCache(t.Context()))
	assert.Equal(t, true, a.send("GET", "/api/config", a.root, nil).get("mcp"))
	assert.Nil(t, a.send("GET", "/api/config", a.user, nil).get("mcp"))
	assert.NotContains(t, string(utils.Must(json.Marshal(a.ResourcesList()))), `"api.mcp"`)
}
