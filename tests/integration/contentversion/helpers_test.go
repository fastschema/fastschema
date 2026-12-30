package contentversion

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	toolservice "github.com/fastschema/fastschema/services/tool"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	noteSchema = `{"name": "note", "namespace": "notes", "label_field": "title", "versions": {"keep": 5}, "fields": [
		{"type": "string", "name": "title", "label": "Title"},
		{"type": "text", "name": "body", "label": "Body", "optional": true},
		{"type": "int", "name": "views", "label": "Views", "optional": true},
		{"type": "relation", "name": "tags", "label": "Tags", "optional": true,
			"relation": {"schema": "tag", "field": "notes", "type": "m2m", "owner": true, "optional": true}}
	]}`
	tagSchema = `{"name": "tag", "namespace": "tags", "label_field": "name", "fields": [
		{"type": "string", "name": "name", "label": "Name"},
		{"type": "relation", "name": "notes", "label": "Notes", "optional": true,
			"relation": {"schema": "note", "field": "tags", "type": "m2m", "owner": false, "optional": true}}
	]}`
)

// target is an empty database.
type target struct {
	name   string
	config db.Config
}

func TestMain(m *testing.M) {
	for _, name := range []string{"MAIL", "AUTH", "STORAGE", "APP_DIR", "DB_DRIVER", "DB_MIGRATION_MODE", "SCHEMA_STORE"} {
		_ = os.Unsetenv(name)
	}
	os.Exit(m.Run())
}

// onDatabases runs the test with an empty database on every server.
func onDatabases(t *testing.T, test func(t *testing.T, d *target)) {
	t.Helper()
	t.Parallel()
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		test(t, &target{"sqlite", db.Config{Driver: "sqlite", Name: filepath.Join(t.TempDir(), "versions.db")}})
	})
	for _, server := range h.MysqlConfigs {
		t.Run(server.Name, func(t *testing.T) {
			t.Parallel()
			test(t, &target{server.Name, newDatabase(t, db.Config{
				Driver: "mysql", Name: "mysql", User: "root", Pass: "123", Host: "127.0.0.1", Port: strconv.Itoa(server.Port),
			}, " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci")})
		})
	}
	for _, server := range h.PostgresConfigs {
		t.Run(server.Name, func(t *testing.T) {
			t.Parallel()
			test(t, &target{server.Name, newDatabase(t, db.Config{
				Driver: "pgx", Name: "postgres", User: "postgres", Pass: "123", Host: "127.0.0.1", Port: strconv.Itoa(server.Port),
			}, "")})
		})
	}
}

// newDatabase creates a database that is removed after the test.
func newDatabase(t *testing.T, server db.Config, options string) db.Config {
	t.Helper()
	config := server
	config.Name = "fastschema_contentversion_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	exec := func(statement string) {
		admin := u.Must(entdbadapter.Connect(&server, u.Must(schema.NewBuilderFromSchemas("", nil))))
		defer func() { _ = admin.Close() }()
		_, err := admin.DB().Exec(statement)
		assert.NoError(t, err, statement)
	}
	exec("CREATE DATABASE " + config.Name + options)
	t.Cleanup(func() {
		if config.Driver == "pgx" {
			exec("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '" + config.Name + "'")
		}
		exec("DROP DATABASE " + config.Name)
	})
	return config
}

// instance is a process of the app.
type instance struct {
	*fastschema.App

	t       *testing.T
	log     *logger.MockLogger
	handler http.HandlerFunc
	token   string
}

func appDir(t *testing.T, schemas map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, u.MkDirs(filepath.Join(dir, "data", "schemas")))
	for name, content := range schemas {
		require.NoError(t, u.WriteFile(filepath.Join(dir, "data", "schemas", name+".json"), content))
	}
	return dir
}

func (d *target) start(t *testing.T, dir string, change ...func(*fs.Config)) *instance {
	t.Helper()
	dbConfig, log := d.config, logger.CreateMockLogger(true)
	config := &fs.Config{Dir: dir, HideResourcesInfo: true, Logger: log, DBConfig: &dbConfig, AppKey: strings.Repeat("k", 32)}
	for _, change := range change {
		change(config)
	}
	app, err := fastschema.New(config)
	require.NoError(t, err)
	t.Cleanup(func() { _ = app.Shutdown() })
	if roles := u.Must(app.DB().DB().Query("SELECT id FROM users")); !roles.Next() {
		require.NoError(t, roles.Close())
		require.NoError(t, toolservice.Setup(t.Context(), app.DB(), log, "admin", "admin@site.local", "password"))
		require.NoError(t, app.UpdateCache(t.Context()))
	} else {
		require.NoError(t, roles.Close())
	}

	i := &instance{App: app, t: t, log: log, handler: u.Must(app.HTTPAdaptor())}
	i.token = i.ok("POST", "/api/auth/local/login", map[string]any{"login": "admin", "password": "password"})["token"].(string)
	return i
}

func (i *instance) send(method, path string, body any) (int, map[string]any) {
	req := httptest.NewRequest(method, path, bytes.NewReader(u.Must(json.Marshal(body))))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+i.token)
	resp := httptest.NewRecorder()
	i.handler(resp, req)
	result := map[string]any{}
	_ = json.Unmarshal(resp.Body.Bytes(), &result)
	return resp.Code, result
}

func (i *instance) ok(method, path string, body any) map[string]any {
	i.t.Helper()
	status, answer := i.send(method, path, body)
	require.Equal(i.t, 200, status, "%s %s: %v", method, path, answer)
	data, _ := answer["data"].(map[string]any)
	return data
}

func (i *instance) create(schemaName string, data map[string]any) string {
	i.t.Helper()
	return i.ok("POST", "/api/content/"+schemaName, data)["id"].(string)
}

// versions are the versions of all records of a table, "1 create" for each.
func (i *instance) versions(table, id string) string {
	i.t.Helper()
	found, err := db.Builder[*fs.ContentVersion](i.DB()).Where(db.EQ("table_name", table), db.EQ("record_id", id)).Get(i.t.Context())
	require.NoError(i.t, err)
	slices.SortFunc(found, func(a, b *fs.ContentVersion) int { return int(a.Number - b.Number) })
	return strings.Join(u.Map(found, func(v *fs.ContentVersion) string { return fmt.Sprintf("%d %s", v.Number, v.Action) }), ", ")
}

// raw sends a request with another token.
func (i *instance) raw(method, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp := httptest.NewRecorder()
	i.handler(resp, req)
	return resp
}

// header returns the number of the version in the answer.
func (i *instance) header(method, path string, body any, status int) string {
	i.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(u.Must(json.Marshal(body))))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+i.token)
	resp := httptest.NewRecorder()
	i.handler(resp, req)
	require.Equal(i.t, status, resp.Code, resp.Body)
	return resp.Header().Get("X-Content-Version")
}

// role creates a user with one role and returns the token.
func (i *instance) role(name string, permissions map[string]string) string {
	i.t.Helper()
	ctx := i.t.Context()
	role := u.Must(db.Create[*fs.Role](ctx, i.DB(), entity.New().Set("name", name)))
	for resource, value := range permissions {
		u.Must(db.Create[*fs.Permission](ctx, i.DB(), entity.New().Set("role_id", role.ID).Set("resource", resource).Set("value", value)))
	}
	u.Must(db.Create[*fs.User](ctx, i.DB(), entity.New().Set("username", name).Set("provider", "local").
		Set("password", "user-password").Set("active", true).Set("roles", []*entity.Entity{entity.New(role.ID)})))
	require.NoError(i.t, i.UpdateCache(ctx))
	return i.ok("POST", "/api/auth/local/login", map[string]any{"login": name, "password": "user-password"})["token"].(string)
}

// exportSchema returns the file of a schema in an export.
func (i *instance) exportSchema(name string) map[string]any {
	i.t.Helper()
	req := httptest.NewRequest("POST", "/api/schema/export", strings.NewReader(`{"schemas": ["`+name+`"]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+i.token)
	resp := httptest.NewRecorder()
	i.handler(resp, req)
	require.Equal(i.t, 200, resp.Code, resp.Body)
	archive, err := zip.NewReader(bytes.NewReader(resp.Body.Bytes()), int64(resp.Body.Len()))
	require.NoError(i.t, err)
	file, err := archive.Open(name + ".json")
	require.NoError(i.t, err)
	defer func() { _ = file.Close() }()
	data := map[string]any{}
	require.NoError(i.t, json.NewDecoder(file).Decode(&data))
	return data
}

func (i *instance) importSchema(data map[string]any) {
	i.t.Helper()
	resp := i.sendImport(data)
	require.Equal(i.t, 200, resp.Code, resp.Body)
}

func (i *instance) sendImport(data map[string]any) *httptest.ResponseRecorder {
	i.t.Helper()
	body := &bytes.Buffer{}
	form := multipart.NewWriter(body)
	file := u.Must(form.CreateFormFile("file", "schema.json"))
	require.NoError(i.t, json.NewEncoder(file).Encode(data))
	require.NoError(i.t, form.Close())
	req := httptest.NewRequest("POST", "/api/schema/import", body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+i.token)
	resp := httptest.NewRecorder()
	i.handler(resp, req)
	return resp
}

// logs reports whether a message of the log has all texts.
func (i *instance) logs(texts ...string) bool {
	return slices.ContainsFunc(i.log.Messages, func(m *logger.MockLoggerMessage) bool {
		return !slices.ContainsFunc(texts, func(text string) bool { return !strings.Contains(m.String(), text) })
	})
}

func (i *instance) exec(statement string) {
	i.t.Helper()
	_, err := i.DB().DB().Exec(statement)
	require.NoError(i.t, err, statement)
}
