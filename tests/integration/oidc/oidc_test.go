package oidc

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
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

// ownProvider signs in everyone with the ID that they send, like an app with a provider
// in Go whose IDs are names that people type.
type ownProvider struct{ fs.AuthProvider }

func (ownProvider) Name() string { return "own" }

func (ownProvider) VerifyIDToken(_ fs.Context, token fs.IDToken) (*fs.User, error) {
	return &fs.User{Provider: "own", ProviderID: token.IDToken, Username: "typed", Active: true}, nil
}

func init() {
	fs.RegisterAuthProviderMaker("own", func(fs.Map, string) (fs.AuthProvider, error) { return ownProvider{}, nil })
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

func (i *instance) loginOwn(id string) int {
	req := httptest.NewRequest("POST", "/api/auth/own/verify_idtoken", strings.NewReader(`{"id_token":"`+id+`"}`))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	i.handler(resp, req)
	return resp.Code
}

func (i *instance) issuer(provider string) string {
	i.t.Helper()
	rows, err := i.DB().Query(i.t.Context(), "SELECT issuer FROM _auth_issuers WHERE provider = '"+provider+"'")
	require.NoError(i.t, err)
	require.Len(i.t, rows, 1)
	if value, ok := rows[0].Get("issuer").([]byte); ok {
		return string(value)
	}
	return rows[0].GetString("issuer")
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
	_, err := old.DB().ExecContext(t.Context(), "DROP TABLE _auth_issuers")
	require.NoError(t, err)
	dbConfig := *old.Config()
	require.NoError(t, old.Close())

	idp := oidctest.New(t)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "token", "id": 7, "login": "octo"})
	}))
	defer github.Close()
	entry := func(idp *oidctest.Provider, settings fs.Map) fs.Map {
		entry := fs.Map{
			"type": "oidc", "issuer": idp.URL, "client_id": oidctest.ClientID, "client_secret": oidctest.ClientSecret,
		}
		maps.Copy(entry, settings)
		return entry
	}
	start := func(mode string, others ...map[string]fs.Map) *instance {
		providers := map[string]fs.Map{"corp": entry(idp, nil), "own": {}, "github": {
			"client_id": "id", "client_secret": "secret", "access_token_url": github.URL, "user_info_url": github.URL,
		}}
		for _, other := range others {
			maps.Copy(providers, other)
		}
		config, log := dbConfig, logger.CreateMockLogger(true)
		config.MigrationMode, config.Hooks, config.Logger = mode, nil, log
		app, err := fastschema.New(&fs.Config{
			Dir: dir, HideResourcesInfo: true, Logger: log, DBConfig: &config, AppKey: strings.Repeat("k", 32),
			AuthConfig: &fs.AuthConfig{EnabledProviders: slices.Sorted(maps.Keys(providers)), Providers: providers},
		})
		require.NoError(t, err)
		return &instance{App: app, t: t, log: log, handler: u.Must(app.HTTPAdaptor())}
	}

	// Without the migration, only the new providers do not work.
	manual := start("manual")
	assert.Equal(t, 200, manual.login("github", idp))
	assert.Equal(t, 200, manual.login("github", idp))
	assert.Equal(t, 200, manual.loginOwn("first"))
	assert.Equal(t, 503, manual.login("corp", idp))
	assert.Contains(t, manual.logs(), "migration", "the log tells what is missing")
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
	assert.Equal(t, idp.URL, first.issuer("corp"))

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

	// So is the same ID at another provider whose name only differs in case.
	_, err = db.Create[*fs.User](t.Context(), first.DB(),
		entity.New().Set("username", "capital").Set("provider", "Corp").Set("provider_id", "user-8").Set("active", true))
	require.NoError(t, err)
	idp.Claims(map[string]any{"sub": "user-8", "email": "eight@site.local", "preferred_username": "eight"})
	if ignoresCase {
		assert.Equal(t, 401, first.login("corp", idp))
	} else {
		assert.Equal(t, 200, first.login("corp", idp))
		assert.Len(t, first.users("corp"), 3)
	}

	// The IDs of other providers are compared by the database, as before.
	assert.Equal(t, 200, first.loginOwn("Maria"))
	assert.Equal(t, 200, first.loginOwn("maria"))
	if ignoresCase {
		assert.Len(t, first.users("own"), 2, "with the one from before the migration")
	} else {
		assert.Len(t, first.users("own"), 3)
	}

	idp.Claims(map[string]any{"sub": "user-2", "email": "admin@site.local"})
	assert.Equal(t, 401, first.login("corp", idp), "the email of a local account")

	// The longest values must fit into the columns.
	long := strings.Repeat("x", 255)
	idp.Claims(map[string]any{"sub": long, "email": "long@site.local", "given_name": long, "preferred_username": "jane"})
	assert.Equal(t, 200, first.login("corp", idp), first.logs())
	assert.Equal(t, 200, second.login("corp", idp))
	idp.Claims(map[string]any{"sub": "user-1", "email": "jane@site.local"})

	testIssuers(t, start, entry)
}

// testIssuers has instances with different issuers for one name.
func testIssuers(t *testing.T, start func(string, ...map[string]fs.Map) *instance, entry func(*oidctest.Provider, fs.Map) fs.Map) {
	t.Helper()
	one, two := oidctest.New(t), oidctest.New(t)
	one.Claims(map[string]any{"email": "one@site.local"})
	two.Claims(map[string]any{"email": "two@site.local"})
	const longest = 255
	issuer := two.URL + "/" + strings.Repeat("r", longest-len(two.URL)-1)
	settings := fs.Map{"issuer": issuer}
	two.Intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.URL.Path, "/r") {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "authorization_endpoint": two.URL + "/authorize",
			"token_endpoint": two.URL + "/token", "jwks_uri": two.URL + "/keys",
		})
		return true
	})
	two.Claims(map[string]any{"iss": issuer})

	first := start("auto", map[string]fs.Map{"race": entry(one, nil)})
	second := start("auto", map[string]fs.Map{"race": entry(two, settings)})
	statuses := [2]map[int]int{{}, {}}
	mu, wg := sync.Mutex{}, sync.WaitGroup{}
	for n := range 12 {
		app, idp := []*instance{first, second}[n%2], []*oidctest.Provider{one, two}[n%2]
		wg.Go(func() {
			status := app.login("race", idp)
			mu.Lock()
			defer mu.Unlock()
			statuses[n%2][status]++
		})
	}
	wg.Wait()
	winner, other := 0, 1
	if first.issuer("race") == issuer {
		winner, other = 1, 0
	}
	assert.Equal(t, []string{one.URL, issuer}[winner], first.issuer("race"))
	assert.Equal(t, map[int]int{200: 6}, statuses[winner], first.logs()+second.logs())
	assert.Equal(t, map[int]int{401: 6}, statuses[other], first.logs()+second.logs())
	assert.Len(t, first.users("race"), 1)
	assert.NoError(t, first.Shutdown())
	assert.NoError(t, second.Shutdown())

	// The other provider takes over the name, with several logins at once.
	idps, issuers, configs := []*oidctest.Provider{one, two}, []string{one.URL, issuer}, []fs.Map{{}, settings}
	replacing := fs.Map{"previous_issuer": issuers[winner]}
	maps.Copy(replacing, configs[other])
	providers := map[string]fs.Map{"race": entry(idps[other], replacing)}
	apps := []*instance{start("auto", providers), start("auto", providers)}
	for n := range 8 {
		wg.Go(func() { assert.Equal(t, 200, apps[n%2].login("race", idps[other])) })
	}
	wg.Wait()
	assert.Equal(t, issuers[other], apps[0].issuer("race"))
	assert.Len(t, apps[0].users("race"), 1, "the same ID is the same person")
	assert.Equal(t, 1, strings.Count(apps[0].logs()+apps[1].logs(), "previous_issuer"))
	for _, app := range apps {
		assert.NoError(t, app.Shutdown())
	}
}
