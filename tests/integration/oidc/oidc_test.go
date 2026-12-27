package oidc

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/internal/oidctest"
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
	testOIDC(t, false, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
		return h.NewSQLiteClient(t, "sqlite", filepath.Join(t.TempDir(), "oidc.db"), migrationDir, sb)
	})
}

func TestMySQL(t *testing.T) {
	for _, cfg := range h.MysqlConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testOIDC(t, true, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewMySQLClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

func TestPostgres(t *testing.T) {
	for _, cfg := range h.PostgresConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testOIDC(t, false, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewPostgresClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

type instance struct {
	*fastschema.App

	t       *testing.T
	log     *logger.MockLogger
	handler http.HandlerFunc
}

func (i *instance) get(target string, cookies []*http.Cookie) *http.Response {
	req := httptest.NewRequest("GET", target, nil)
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	resp := httptest.NewRecorder()
	i.handler(resp, req)
	return resp.Result()
}

// login signs in with the provider and returns the status.
func (i *instance) login(name string, idp *oidctest.Provider) int {
	i.t.Helper()
	resp := i.get("/api/auth/"+name+"/login", nil)
	require.Equal(i.t, 302, resp.StatusCode)
	callback := idp.Authorize(i.t, resp.Header.Get("Location"))
	return i.get(callback.RequestURI(), resp.Cookies()).StatusCode
}

func (i *instance) users(provider string) []*fs.User {
	i.t.Helper()
	users, err := db.Builder[*fs.User](i.DB()).Where(db.EQ("provider", provider)).Get(i.t.Context())
	require.NoError(i.t, err)
	return users
}

func (i *instance) logs() string {
	text := strings.Builder{}
	for _, message := range i.log.All() {
		text.WriteString(message.String() + "\n")
	}
	return text.String()
}

// testOIDC starts the app with a database of a version without OpenID Connect.
func testOIDC(t *testing.T, ignoresCase bool, create createClient) {
	for _, name := range []string{"MAIL", "AUTH", "STORAGE", "APP_DIR", "DB_DRIVER", "DB_MIGRATION_MODE"} {
		t.Setenv(name, "")
	}
	dir := t.TempDir()
	schemaDir, migrationDir := filepath.Join(dir, "data", "schemas"), filepath.Join(dir, "data", "migrations")
	require.NoError(t, u.MkDirs(schemaDir, migrationDir))
	old := create(t, u.Must(schema.NewBuilderFromDir(schemaDir, fs.SystemSchemaTypes...)), migrationDir).C
	require.NoError(t, toolservice.Setup(t.Context(), old, logger.CreateMockLogger(true), "admin", "admin@site.local", "password"))
	_, err := old.DB().ExecContext(t.Context(), "ALTER TABLE users DROP COLUMN provider_issuer")
	require.NoError(t, err)
	dbConfig := *old.Config()
	require.NoError(t, old.Close())

	idp := oidctest.New(t)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "token", "id": 7, "login": "octo"})
	}))
	defer github.Close()
	start := func(mode string) *instance {
		config, log := dbConfig, logger.CreateMockLogger(true)
		config.MigrationMode, config.Hooks, config.Logger = mode, nil, log
		app, err := fastschema.New(&fs.Config{
			Dir: dir, HideResourcesInfo: true, Logger: log, DBConfig: &config, AppKey: strings.Repeat("k", 32),
			AuthConfig: &fs.AuthConfig{
				EnabledProviders: []string{"corp", "github"},
				Providers: map[string]fs.Map{
					"corp": {
						"type": "oidc", "issuer": idp.URL,
						"client_id": oidctest.ClientID, "client_secret": oidctest.ClientSecret,
					},
					"github": {
						"client_id": "id", "client_secret": "secret", "access_token_url": github.URL, "user_info_url": github.URL,
					},
				},
			},
		})
		require.NoError(t, err)
		return &instance{App: app, t: t, log: log, handler: u.Must(app.HTTPAdaptor())}
	}

	// Without the migration, only the new providers do not work.
	manual := start("manual")
	assert.Equal(t, 200, manual.login("github", idp))
	assert.Equal(t, 200, manual.login("github", idp))
	assert.Equal(t, 500, manual.login("corp", idp))
	assert.Contains(t, manual.logs(), "provider_issuer", "the log tells what is missing")
	assert.Len(t, manual.users("github"), 1)
	assert.Empty(t, manual.users("corp"))
	require.NoError(t, manual.Shutdown())

	first, second := start("auto"), start("auto")
	defer func() {
		assert.NoError(t, first.Shutdown())
		assert.NoError(t, second.Shutdown())
	}()
	assert.Equal(t, 200, first.login("github", idp), "the account from before")
	assert.Len(t, first.users("github"), 1)

	wg := sync.WaitGroup{}
	for n := range 8 {
		app := []*instance{first, second}[n%2]
		wg.Go(func() { assert.Equal(t, 200, app.login("corp", idp)) })
	}
	wg.Wait()
	users := first.users("corp")
	require.Len(t, users, 1)
	assert.Equal(t, "user-1", users[0].ProviderID)
	assert.Equal(t, idp.URL, users[0].ProviderIssuer)

	// This is another person. Databases that see no difference must not mix them up.
	idp.Claims(map[string]any{"sub": "USER-1", "email": "other@site.local"})
	if ignoresCase {
		assert.Equal(t, 401, first.login("corp", idp))
		assert.Contains(t, first.logs(), "upper and lower case")
		assert.Len(t, first.users("corp"), 1)
	} else {
		assert.Equal(t, 200, first.login("corp", idp))
		assert.Len(t, first.users("corp"), 2)
	}

	idp.Claims(map[string]any{"sub": "user-2", "email": "admin@site.local"})
	assert.Equal(t, 401, first.login("corp", idp), "the email of a local account")

	// The longest values must fit into the columns.
	long := strings.Repeat("x", 255)
	idp.Claims(map[string]any{"sub": long, "email": "long@site.local", "given_name": long, "preferred_username": "jane"})
	assert.Equal(t, 200, first.login("corp", idp), first.logs())
	assert.Equal(t, 200, second.login("corp", idp))
}
