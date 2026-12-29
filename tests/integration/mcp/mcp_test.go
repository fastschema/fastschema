package mcp

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/apikey"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	toolservice "github.com/fastschema/fastschema/services/tool"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const articleSchema = `{
	"name": "article", "namespace": "articles", "label_field": "title",
	"fields": [
		{"type": "string", "name": "title", "label": "Title", "sortable": true},
		{"type": "string", "name": "code", "label": "Code", "unique": true, "optional": true},
		{"type": "int64", "name": "views", "label": "Views", "optional": true, "sortable": true},
		{"type": "time", "name": "published", "label": "Published", "optional": true},
		{"type": "json", "name": "extra", "label": "Extra", "optional": true},
		{"type": "relation", "name": "tags", "label": "Tags", "optional": true,
			"relation": {"schema": "tag", "field": "articles", "type": "m2m", "owner": true, "optional": true}}
	]
}`

const tagSchema = `{
	"name": "tag", "namespace": "tags", "label_field": "name",
	"fields": [
		{"type": "string", "name": "name", "label": "Name"},
		{"type": "relation", "name": "articles", "label": "Articles", "optional": true,
			"relation": {"schema": "article", "field": "tags", "type": "m2m", "optional": true}}
	]
}`

type createClient func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient

func TestSQLite(t *testing.T) {
	testTools(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
		return h.NewSQLiteClient(t, "sqlite", filepath.Join(t.TempDir(), "mcp.db"), migrationDir, sb)
	})
}

func TestMySQL(t *testing.T) {
	for _, cfg := range h.MysqlConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testTools(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewMySQLClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

func TestPostgres(t *testing.T) {
	for _, cfg := range h.PostgresConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testTools(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewPostgresClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

type withKey string

func (key withKey) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+string(key))
	return http.DefaultTransport.RoundTrip(req)
}

func testTools(t *testing.T, create createClient) {
	for _, name := range []string{"MAIL", "AUTH", "STORAGE", "APP_DIR", "DB_DRIVER", "DB_MIGRATION_MODE", "MCP_ENABLED"} {
		t.Setenv(name, "")
	}
	dir := t.TempDir()
	schemaDir, migrationDir := filepath.Join(dir, "data", "schemas"), filepath.Join(dir, "data", "migrations")
	require.NoError(t, u.MkDirs(schemaDir, migrationDir))
	require.NoError(t, u.WriteFile(filepath.Join(schemaDir, "article.json"), articleSchema))
	require.NoError(t, u.WriteFile(filepath.Join(schemaDir, "tag.json"), tagSchema))
	client := create(t, u.Must(schema.NewBuilderFromDir(schemaDir, fs.SystemSchemaTypes...)), migrationDir).C
	log := logger.CreateMockLogger(true)
	require.NoError(t, toolservice.Setup(t.Context(), client, log, "admin", "admin@site.local", "password"))
	config := *client.Config()
	require.NoError(t, client.Close())
	config.Hooks, config.Logger = nil, log

	app, err := fastschema.New(&fs.Config{
		Dir: dir, HideResourcesInfo: true, Logger: log, DBConfig: &config, MCPConfig: &fs.MCPConfig{Enabled: true},
	})
	require.NoError(t, err)
	defer func() { assert.NoError(t, app.Shutdown()) }()
	server := httptest.NewServer(http.HandlerFunc(u.Must(app.HTTPAdaptor())))
	defer server.Close()

	httpClient := &http.Client{Transport: withKey(createKey(t, app)), Timeout: 30 * time.Second}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(
		t.Context(), &mcp.StreamableClientTransport{
			Endpoint: server.URL + "/api/mcp", MaxRetries: -1, HTTPClient: httpClient,
		}, nil,
	)
	require.NoError(t, err)
	defer func() { _ = session.Close() }()
	tools, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	assert.Len(t, tools.Tools, 7)
	call := func(name string, args map[string]any) (map[string]any, string) {
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		require.NoError(t, err)
		data, _ := result.StructuredContent.(map[string]any)
		text := result.Content[0].(*mcp.TextContent).Text
		require.Equal(t, result.IsError, data == nil, text)
		return data, text
	}
	create1 := func(schemaName string, data map[string]any) map[string]any {
		answer, text := call("create_record", map[string]any{"schema": schemaName, "data": data})
		require.NotNil(t, answer, text)
		return answer["record"].(map[string]any)
	}

	schemas, _ := call("list_schemas", map[string]any{"search": "a"})
	assert.Equal(t, json.Number("2"), schemas["total"])
	described, _ := call("describe_schema", map[string]any{"schema": "article"})
	assert.Equal(t, "id", described["primary_field"])

	const title = "Gr\u00f6\u00dfe \u6e2c\u8a66 \U0001f600"
	tag := create1("tag", map[string]any{"name": "news"})
	ids := []any{}
	for i, code := range []string{"a", "b", "c"} {
		article := create1("article", map[string]any{
			"title": title, "code": code, "views": i, "published": "2026-01-02T03:04:05Z", "extra": map[string]any{"a": []any{1, "x"}},
			"tags": []any{map[string]any{"id": tag["id"]}},
		})
		ids = append(ids, article["id"])
	}
	_, text := call("create_record", map[string]any{"schema": "article", "data": map[string]any{"title": "x", "code": "a"}})
	assert.Contains(t, text, "A record with the same value already exists")

	list, text := call("list_records", map[string]any{
		"schema": "article", "filter": map[string]any{"views": map[string]any{"$gte": 1}, "tags.name": "news"},
		"sort": "-views", "select": []any{"id", "title", "tags.name"}, "limit": 1, "page": 2,
	})
	require.NotNil(t, list, text)
	assert.Equal(t, json.Number("2"), list["total"])
	record := list["items"].([]any)[0].(map[string]any)
	assert.Equal(t, ids[1], record["id"])
	assert.Equal(t, title, record["title"])
	assert.Equal(t, "news", record["tags"].([]any)[0].(map[string]any)["name"])

	updated, text := call("update_record", map[string]any{
		"schema": "article", "id": ids[0], "data": map[string]any{"title": "new", "$clear": map[string]any{"tags": true}},
	})
	require.NotNil(t, updated, text)
	got, text := call("get_record", map[string]any{"schema": "article", "id": ids[0], "select": []any{"title", "code", "extra", "tags"}})
	require.NotNil(t, got, text)
	record = got["record"].(map[string]any)
	assert.Equal(t, "new", record["title"])
	assert.Equal(t, "a", record["code"])
	assert.Empty(t, record["tags"])

	deleted, text := call("delete_record", map[string]any{"schema": "article", "id": ids[0]})
	require.NotNil(t, deleted, text)
	_, text = call("get_record", map[string]any{"schema": "article", "id": ids[0]})
	assert.Contains(t, text, `"status":404`)

	// The same record as over REST.
	req := u.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/content/article?limit=10&page=1", nil))
	resp, err := httpClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	rest := struct{ Data json.RawMessage }{}
	body := u.Must(io.ReadAll(resp.Body))
	require.Equal(t, 200, resp.StatusCode, string(body))
	require.NoError(t, json.Unmarshal(body, &rest))
	list, text = call("list_records", map[string]any{"schema": "article"})
	assert.JSONEq(t, string(rest.Data), text)
	assert.Len(t, list["items"], 2)
}

// createKey returns a key that can change all articles and tags.
func createKey(t *testing.T, app *fastschema.App) string {
	t.Helper()
	role, err := db.Create[*fs.Role](t.Context(), app.DB(), entity.New().Set("name", u.RandomString(10)))
	require.NoError(t, err)
	for _, name := range []string{"article", "tag"} {
		_, err = db.Create[*fs.Permission](t.Context(), app.DB(), entity.New().
			Set("role_id", role.ID).Set("resource", "api.content."+name+".*").Set("value", "allow"))
		require.NoError(t, err)
	}
	require.NoError(t, app.UpdateCache(t.Context()))
	text, key := apikey.New()
	_, err = db.Create[*fs.APIKey](t.Context(), app.DB(), entity.New().
		Set("name", "test").Set("key_id", key.ID).Set("key_hash", key.Hash).Set("role_ids", []string{role.ID.String()}).
		Set("created_by", uuid.New()).Set("created_at", time.Now()).Set("expires_at", time.Now().Add(time.Hour)))
	require.NoError(t, err)

	return text
}
