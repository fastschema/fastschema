package apikey

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	toolservice "github.com/fastschema/fastschema/services/tool"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type createClient func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient

func TestSQLite(t *testing.T) {
	testUpgrade(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
		return h.NewSQLiteClient(t, "sqlite", filepath.Join(t.TempDir(), "apikey.db"), migrationDir, sb)
	})
}

func TestMySQL(t *testing.T) {
	for _, cfg := range h.MysqlConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testUpgrade(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewMySQLClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

func TestPostgres(t *testing.T) {
	for _, cfg := range h.PostgresConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testUpgrade(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewPostgresClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

// testUpgrade starts the app with a database that has no table for the keys yet.
func testUpgrade(t *testing.T, create createClient) {
	for _, name := range []string{"MAIL", "AUTH", "STORAGE", "APP_DIR", "DB_DRIVER", "DB_MIGRATION_MODE"} {
		t.Setenv(name, "")
	}
	withoutKeys := u.Filter(fs.SystemSchemaTypes, func(s any) bool { _, isKey := s.(fs.APIKey); return !isKey })
	require.Len(t, withoutKeys, len(fs.SystemSchemaTypes)-1)
	dir := t.TempDir()
	migrationDir := filepath.Join(dir, "data", "migrations")
	require.NoError(t, u.MkDirs(migrationDir))
	old := create(t, u.Must(schema.NewBuilderFromDir(t.TempDir(), withoutKeys...)), migrationDir).C
	log := logger.CreateMockLogger(true)
	require.NoError(t, toolservice.Setup(t.Context(), old, log, "admin", "admin@site.local", "password"))
	config := *old.Config()
	require.NoError(t, old.Close())

	const keyName = "Gr\u00f6\u00dfe \u6e2c\u8a66"
	const unknown = "fsk_aaaaaaaaaaaa_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	run := func(mode string, check func(app *fastschema.App, send func(method, path, token string, body any) (int, map[string]any))) {
		dbConfig := config
		dbConfig.MigrationMode, dbConfig.Hooks, dbConfig.Logger, dbConfig.LogQueries = mode, nil, log, true
		app, err := fastschema.New(&fs.Config{Dir: dir, HideResourcesInfo: true, Logger: log, DBConfig: &dbConfig})
		require.NoError(t, err)
		defer func() { assert.NoError(t, app.Shutdown()) }()
		handler := u.Must(app.HTTPAdaptor())
		check(app, func(method, path, token string, body any) (int, map[string]any) {
			req := httptest.NewRequest(method, path, bytes.NewReader(u.Must(json.Marshal(body))))
			req.Header.Set("Content-Type", "application/json")
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			resp := httptest.NewRecorder()
			handler(resp, req)
			result := struct{ Data map[string]any }{}
			_ = json.Unmarshal(resp.Body.Bytes(), &result)
			return resp.Code, result.Data
		})
	}
	login := func(send func(method, path, token string, body any) (int, map[string]any)) string {
		status, data := send("POST", "/api/auth/local/login", "", map[string]any{"login": "admin", "password": "password"})
		require.Equal(t, 200, status)
		return data["token"].(string)
	}

	// Without the migration, only the keys do not work.
	run("manual", func(_ *fastschema.App, send func(string, string, string, any) (int, map[string]any)) {
		token := login(send)
		status, _ := send("GET", "/api/content/user", token, nil)
		assert.Equal(t, 200, status)
		status, _ = send("GET", "/api/api-key", token, nil)
		assert.Equal(t, 500, status)
		status, _ = send("GET", "/api/config/brand", unknown, nil)
		assert.Equal(t, 500, status)
	})

	var key, id, hash string
	run("auto", func(app *fastschema.App, send func(string, string, string, any) (int, map[string]any)) {
		token := login(send)
		role, err := db.Create[*fs.Role](t.Context(), app.DB(), entity.New().Set("name", "reader"))
		require.NoError(t, err)
		_, err = db.Create[*fs.Permission](t.Context(), app.DB(), entity.New().
			Set("role_id", role.ID).Set("resource", "api.content.user.list").Set("value", "allow"))
		require.NoError(t, err)
		status, created := send("POST", "/api/api-key", token, map[string]any{"name": keyName, "role_ids": []any{role.ID}})
		require.Equal(t, 200, status)
		key, id = created["key"].(string), created["id"].(string)
		status, _ = send("GET", "/api/content/user", key, nil)
		assert.Equal(t, 200, status)
		status, _ = send("GET", "/api/content/file", key, nil)
		assert.Equal(t, 403, status)
		status, _ = send("GET", "/api/content/user", unknown, nil)
		assert.Equal(t, 401, status)
		stored, err := db.Builder[*fs.APIKey](app.DB()).Where(db.EQ("id", id)).Only(t.Context())
		require.NoError(t, err)
		assert.Empty(t, stored.KeyHash, "queries do not return the hash")
		assert.Equal(t, []string{role.ID.String()}, stored.RoleIDs)
		rows, err := app.DB().Query(t.Context(), "SELECT key_hash FROM _api_keys")
		require.NoError(t, err)
		require.Len(t, rows, 1)
		switch value := rows[0].Get("key_hash").(type) {
		case []byte:
			hash = string(value)
		case string:
			hash = value
		}
		assert.Len(t, hash, 64)
	})

	// The first app stored the use before it closed the database.
	run("auto", func(_ *fastschema.App, send func(string, string, string, any) (int, map[string]any)) {
		status, list := send("GET", "/api/api-key", login(send), nil)
		require.Equal(t, 200, status)
		require.Len(t, list["items"], 1)
		item := list["items"].([]any)[0].(map[string]any)
		assert.Equal(t, keyName, item["name"])
		assert.Equal(t, "active", item["status"])
		require.NotNil(t, item["last_used_at"])
		assert.WithinDuration(t, time.Now(), u.Must(time.Parse(time.RFC3339, item["last_used_at"].(string))), time.Minute)
		status, _ = send("GET", "/api/content/user", key, nil)
		assert.Equal(t, 200, status)
		status, revoked := send("DELETE", "/api/api-key/"+id, login(send), nil)
		require.Equal(t, 200, status)
		assert.Equal(t, "revoked", revoked["status"])
		status, _ = send("GET", "/api/content/user", key, nil)
		assert.Equal(t, 401, status)
	})

	for _, message := range log.Messages {
		assert.NotContains(t, message.String(), hash)
		assert.NotContains(t, message.String(), key[17:])
	}
}
