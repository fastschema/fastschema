package fastschema_test

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	fhws "github.com/fasthttp/websocket"
	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The schema of the keys does not exist for the API, not even for a root user.
func TestAPIKeySchemaIsHidden(t *testing.T) {
	a := newAPIKeyApp(t)
	key, id := a.createKey(a.editor)
	hash := a.storedKey(id).GetString("key_hash")
	relation := func(name, namespace, target string) map[string]any {
		return map[string]any{
			"name": name, "namespace": namespace, "label_field": "title", "fields": []map[string]any{
				{"type": "string", "name": "title", "label": "Title"},
				{"type": "relation", "name": "keys", "label": "Keys", "optional": true, "relation": map[string]any{
					"schema": target, "field": "notes", "type": "m2m", "owner": true,
				}},
			},
		}
	}
	note := relation("note", "notes", "post")
	post := utils.Must(utils.ParseHJSON[map[string]any]([]byte(postSchema)))
	renamed := func(rename ...map[string]any) map[string]any {
		return map[string]any{"schema": post, "rename_fields": []any{}, "rename_tables": rename}
	}
	moved := utils.Must(utils.ParseHJSON[map[string]any]([]byte(postSchema)))
	moved["namespace"] = "_API_KEYS"
	sameTable := relation("note", "_api_keys", "post")

	for _, tt := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/content/_api_key", nil},
		{"GET", "/api/content/_api_key?select=key_hash&filter={\"key_hash\":{\"$like\":\"a%\"}}&sort=key_hash", nil},
		{"GET", "/api/content/_api_key/" + id, nil},
		{"POST", "/api/content/_api_key", map[string]any{"name": "x"}},
		{"PUT", "/api/content/_api_key/" + id, map[string]any{"role_ids": []string{}}},
		{"PUT", "/api/content/_api_key/update?filter={}", map[string]any{"name": "x"}},
		{"DELETE", "/api/content/_api_key/" + id, nil},
		{"DELETE", "/api/content/_api_key/delete?filter={}", nil},
		{"GET", "/api/schema/_api_key", nil},
		{"PUT", "/api/schema/_api_key", renamed()},
		{"DELETE", "/api/schema/_api_key", nil},
		{"POST", "/api/schema", relation("_api_key", "_api_keys", "post")},
		{"POST", "/api/schema", relation("note", "notes", "_api_key")},
		{"POST", "/api/schema", sameTable},
		{"POST", "/api/schema/export", map[string]any{"schemas": []string{"_api_key"}}},
		{"PUT", "/api/schema/post", renamed(map[string]any{"type": "table", "from": "_api_keys", "to": "stolen"})},
		{"PUT", "/api/schema/post", renamed(map[string]any{"type": "table", "from": "posts", "to": "_API_keys"})},
		{"PUT", "/api/schema/post", map[string]any{"schema": moved}},
	} {
		for name, token := range map[string]string{"root": a.root, "user": a.user, "key": key} {
			resp := a.send(tt.method, tt.path, token, tt.body)
			assert.Contains(t, []int{400, 403, 404, 422}, resp.status, "%s %s %s: %s", name, tt.method, tt.path, resp.body)
			assert.NotContains(t, resp.body, hash)
		}
	}
	// An update that is valid for any other schema.
	keys := utils.Must(a.SchemaBuilder().Schema("_api_key")).Clone()
	keys.Fields = append(keys.Fields, &schema.Field{Type: schema.TypeString, Name: "note", Label: "Note", Optional: true})
	for name, token := range map[string]string{"root": a.root, "user": a.user, "key": key} {
		resp := a.send("PUT", "/api/schema/_api_key", token, map[string]any{"schema": keys})
		assert.Equal(t, 404, resp.status, "%s: %s", name, resp.body)
	}
	assert.NoFileExists(t, filepath.Join(a.Config().Dir, "data", "schemas", "_api_key.json"))

	// The schema builder uses an existing schema with the name of the junction table.
	for _, junction := range []map[string]any{
		{"junction_table": "_api_key"},
		{"junction_table": "_api_keys"},
		{"junction_table": "_API_KEYS"},
		{"source_column": "_api", "target_column": "key"},
		{"source_column": "key", "target_column": "_api"},
	} {
		linked := relation("linked", "linkeds", "post")
		maps.Copy(linked["fields"].([]map[string]any)[1]["relation"].(map[string]any), junction)
		resp := a.send("POST", "/api/schema", a.root, linked)
		assert.Equal(t, 400, resp.status, "%v: %s", junction, resp.body)
		assert.Regexp(t, `(?i)cannot use the (schema|table) '_api_key`, resp.body)

		changed := utils.Must(utils.ParseHJSON[map[string]any]([]byte(postSchema)))
		changed["fields"] = append(changed["fields"].([]any), linked["fields"].([]map[string]any)[1])
		resp = a.send("PUT", "/api/schema/post", a.root, map[string]any{"schema": changed})
		assert.Equal(t, 400, resp.status, "%v: %s", junction, resp.body)
	}

	for name, status := range map[string]int{"_api_key.json": 400, "related.json": 400, "secrets.json": 200} {
		resp := a.upload("/api/schema/import", a.root, name)
		assert.Equal(t, status, resp.status, "%s: %s", name, resp.body)
	}
	files := utils.Must(filepath.Glob(filepath.Join(a.Config().Dir, "data", "schemas", "*.json")))
	assert.Len(t, files, 2, "%v", files)
	assert.Equal(t, 200, a.send("POST", "/api/schema", a.root, note).status, "relations to other schemas work")
	assert.Equal(t, 200, a.send("GET", "/api/content/post", key, nil).status, "the key was not changed")

	for _, path := range []string{"/api/schema", "/api/config"} {
		for _, token := range []string{a.root, a.user} {
			body := a.send("GET", path, token, nil).body
			assert.NotContains(t, body, "_api_key")
			assert.NotContains(t, body, "api-key")
		}
	}
	spec := string(utils.Must(a.CreateOpenAPISpec()))
	assert.NotContains(t, spec, "_api_key")
	assert.NotContains(t, spec, "key_hash")
	assert.Contains(t, spec, "/api/api-key/{id}")
}

func TestAPIKeySchemaCannotBeChangedByFiles(t *testing.T) {
	for name, content := range map[string]string{
		"table": `{"name": "note", "namespace": "_api_keys", "label_field": "title", "fields": [{"type": "string", "name": "title", "label": "Title"}]}`,
		"junction": `{"name": "junction", "namespace": "junctions", "label_field": "title", "fields": [
			{"type": "string", "name": "title", "label": "Title"},
			{"type": "relation", "name": "next", "label": "Next", "optional": true, "relation": {
				"schema": "junction", "field": "previous", "type": "m2m", "owner": true, "junction_table": "_api_key"}},
			{"type": "relation", "name": "previous", "label": "Previous", "optional": true, "relation": {
				"schema": "junction", "field": "next", "type": "m2m", "junction_table": "_api_key"}}]}`,
		"own fields": `{"name": "_api_key", "namespace": "_api_keys", "label_field": "title", "fields": [{"type": "string", "name": "title", "label": "Title"}]}`,
		"_api_key":   `{"name": "_api_key", "namespace": "other", "label_field": "name", "fields": []}`,
	} {
		clearEnvs(t)
		dir := tempDir(t)
		require.NoError(t, utils.MkDirs(dir+"/data/schemas"))
		require.NoError(t, os.WriteFile(dir+"/data/schemas/"+name+".json", []byte(content), 0o600))
		_, err := fastschema.New(&fs.Config{HideResourcesInfo: true, Dir: dir})
		assert.ErrorContains(t, err, "_api_key", name)
	}
}

// The queries in the log have their arguments.
func TestAPIKeyHashIsNotLogged(t *testing.T) {
	a := newAPIKeyApp(t, func(_ *fastschema.App, config *fs.Config) {
		config.DBConfig = &db.Config{
			Driver: "sqlite", Name: filepath.Join(config.Dir, "test.db"), LogQueries: true, Logger: config.Logger,
		}
	})
	key, id := a.createKey(a.editor)
	require.Equal(t, 200, a.send("GET", "/api/content/post", key, nil).status)
	hash, logged := a.storedKey(id).GetString("key_hash"), false
	require.Len(t, hash, 64)
	for _, message := range a.log.Messages {
		logged = logged || strings.Contains(message.String(), "INSERT INTO `_api_keys`")
		assert.NotContains(t, message.String(), hash)
		assert.NotContains(t, message.String(), key[17:])
	}
	assert.True(t, logged)
}

func TestAPIKeyRealtime(t *testing.T) {
	a := newAPIKeyApp(t)
	address := a.listen()
	dial := func(path, token string, header http.Header) (*fhws.Conn, int) {
		dialer := &fhws.Dialer{}
		if token != "" {
			dialer.Subprotocols = []string{"Authorization", token}
		}
		conn, resp, err := dialer.Dial("ws://"+address+path, header)
		if resp == nil {
			require.NoError(t, err)
		}
		defer func() { _ = resp.Body.Close() }()
		if err != nil {
			return nil, resp.StatusCode
		}
		t.Cleanup(func() { _ = conn.Close() })
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))
		return conn, resp.StatusCode
	}
	subscribe := func(token string, header http.Header) *fhws.Conn {
		conn, status := dial("/api/realtime/content?schema=post", token, header)
		require.Equal(t, 101, status)
		require.NoError(t, conn.WriteMessage(fhws.TextMessage, []byte("ready")))
		_, _, err := conn.ReadMessage()
		require.NoError(t, err)
		return conn
	}
	post := func(title string) {
		require.Equal(t, 200, a.send("POST", "/api/content/post", a.root, map[string]any{"title": title}).status)
	}

	for name, end := range map[string]func(id string, role *fs.Role){
		"nothing": func(string, *fs.Role) {},
		"revoked": func(id string, _ *fs.Role) {
			require.Equal(t, 200, a.send("DELETE", "/api/api-key/"+id, a.root, nil).status)
		},
		"expired": func(id string, _ *fs.Role) { a.setKey(id, "expires_at", time.Now().Add(-time.Minute)) },
		"root role": func(_ string, role *fs.Role) {
			_, err := db.Update[*fs.Role](t.Context(), a.DB(), entity.New().Set("root", true), []*db.Predicate{db.EQ("id", role.ID)})
			require.NoError(t, err)
		},
		"permission": func(_ string, role *fs.Role) {
			_, err := db.Delete[*fs.Permission](t.Context(), a.DB(), []*db.Predicate{db.EQ("role_id", role.ID)})
			require.NoError(t, err)
		},
	} {
		role := a.createRole("realtime "+name, "api.realtime.content.post.*")
		key, id := a.createKey(role)
		conn := subscribe(key, nil)
		post("before")
		_, message, err := conn.ReadMessage()
		require.NoError(t, err, name)
		assert.Contains(t, string(message), "before")
		end(id, role)
		post("after")
		_, message, err = conn.ReadMessage()
		if name == "nothing" {
			require.NoError(t, err)
			assert.Contains(t, string(message), "after")
			continue
		}
		assert.Empty(t, string(message), name)
		assert.True(t, fhws.IsCloseError(err, fhws.ClosePolicyViolation), "%s: %v", name, err)
	}

	// A bad key does not fall back to the cookie.
	cookie := http.Header{"Cookie": {"token=" + a.root}}
	_, status := dial("/api/realtime/content?schema=post", "fsk_wrong", cookie)
	assert.Equal(t, 401, status)

	// Nobody can subscribe to the keys.
	key, _ := a.createKey(a.editor)
	for _, token := range []string{a.root, a.user, key} {
		conn, status := dial("/api/realtime/content?schema=_api_key", token, nil)
		if status != 101 {
			continue
		}
		_, _, err := conn.ReadMessage()
		assert.True(t, fhws.IsCloseError(err, fhws.CloseNormalClosure, fhws.ClosePolicyViolation), "%v", err)
		assert.ErrorContains(t, err, "schema not found")
	}
}
