package contentversion

import (
	"bytes"
	"encoding/json"
	"fmt"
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
	config.Name = "fs020vr_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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

func (i *instance) exec(statement string) {
	i.t.Helper()
	_, err := i.DB().DB().Exec(statement)
	require.NoError(i.t, err, statement)
}
