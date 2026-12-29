package fastschema_test

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/internal/oidctest"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// issuers returns the stored issuers by the name of the provider.
func (a *oidcApp) issuers() map[string]string {
	a.t.Helper()
	rows, err := a.DB().Query(context.Background(), "SELECT provider, issuer FROM _auth_issuers")
	require.NoError(a.t, err)
	issuers := map[string]string{}
	for _, row := range rows {
		issuers[row.GetString("provider")] = row.GetString("issuer")
	}
	return issuers
}

// TestOIDCAnotherIssuer starts the app again with another provider under the same name.
func TestOIDCAnotherIssuer(t *testing.T) {
	first, second, third := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	dir := t.TempDir()
	start := func(idp *oidctest.Provider, settings fs.Map) *oidcApp { return newOIDCApp(t, dir, corp(idp, settings)) }
	refused := func(app *oidcApp, idp *oidctest.Provider, stored string) {
		t.Helper()
		status, answer := app.login(idp)
		assert.Equal(t, 401, status, answer)
		assert.NotContains(t, answer, stored)
		assert.Contains(t, app.logs(), "login refused")
		assert.Contains(t, app.logs(), `"`+stored+`"`)
		assert.Contains(t, app.logs(), `"`+idp.URL+`"`)
		assert.Contains(t, app.logs(), "the accounts belong to")
		assert.NotContains(t, app.logs(), "previous_issuer")
		assert.Equal(t, map[string]string{"corp": stored}, app.issuers())
	}

	app := start(first, nil)
	assert.Empty(t, app.issuers())
	status, answer := app.login(first)
	require.Equal(t, 200, status, answer)
	assert.Equal(t, map[string]string{"corp": first.URL}, app.issuers())

	other := start(second, nil)
	refused(other, second, first.URL)
	second.Claims(map[string]any{"sub": "user-10", "email": "other@site.local", "preferred_username": "other"})
	refused(other, second, first.URL)
	require.Len(t, other.users("corp"), 1, "a new person is refused as well")
	second.Claims(map[string]any{"sub": "user-1"})

	// Only the stored issuer can be replaced, letter by letter.
	for _, previous := range []string{third.URL, first.URL + "/", strings.ToUpper(first.URL)} {
		refused(start(second, fs.Map{"previous_issuer": previous}), second, first.URL)
	}

	moved := start(second, fs.Map{"previous_issuer": first.URL})
	for range 2 {
		status, answer = moved.login(second)
		require.Equal(t, 200, status, answer)
	}
	assert.Len(t, moved.users("corp"), 1, "the account from before")
	assert.Equal(t, map[string]string{"corp": second.URL}, moved.issuers())
	assert.Equal(t, 1, strings.Count(moved.logs(), "previous_issuer"), "the log tells the change once")

	// The setting has no effect when it stays there.
	refused(start(third, fs.Map{"previous_issuer": first.URL}), third, second.URL)
	refused(start(first, nil), first, second.URL)
}

// The first login decides about the issuer, also if it creates no account. If that was a
// test with a wrong issuer, the log tells how to correct it.
func TestOIDCWrongIssuerWithoutAccounts(t *testing.T) {
	wrong, right := oidctest.New(t), oidctest.New(t)
	right.Claims(map[string]any{"email": "jane@company.local"})
	dir := t.TempDir()
	start := func(idp *oidctest.Provider, settings fs.Map) *oidcApp {
		config := corp(idp, settings)
		config.Registration = &fs.RegistrationPolicy{AllowedEmailDomains: []string{"company.local"}}
		return newOIDCApp(t, dir, config)
	}
	app := start(wrong, nil)
	status, answer := app.login(wrong)
	require.Equal(t, 400, status, answer)
	require.Empty(t, app.users("corp"))
	require.Equal(t, map[string]string{"corp": wrong.URL}, app.issuers())

	app = start(right, nil)
	status, answer = app.login(right)
	assert.Equal(t, 401, status, answer)
	assert.NotContains(t, answer, "previous_issuer")
	assert.Contains(t, app.logs(), "there are no accounts of this provider")
	assert.Contains(t, app.logs(), "previous_issuer")
	assert.NotContains(t, app.logs(), "the accounts belong to")
	assert.Contains(t, app.logs(), `"`+wrong.URL+`"`)
	assert.Equal(t, map[string]string{"corp": wrong.URL}, app.issuers(), "the row is not replaced by itself")

	app = start(right, fs.Map{"previous_issuer": wrong.URL})
	status, answer = app.login(right)
	assert.Equal(t, 200, status, answer)
	assert.Equal(t, map[string]string{"corp": right.URL}, app.issuers())
	assert.Len(t, app.users("corp"), 1)
}

// Accounts with the name of the provider that are older than its first login are of
// another provider, or somebody made them by hand.
func TestOIDCAccountsWithoutIssuer(t *testing.T) {
	idp := oidctest.New(t)
	for _, settings := range []fs.Map{nil, {"previous_issuer": "https://login.example.com"}} {
		app := newOIDCApp(t, t.TempDir(), corp(idp, settings))
		_, err := db.Create[*fs.User](context.Background(), app.DB(),
			entity.New().Set("username", "old").Set("provider", "corp").Set("provider_id", "user-9").Set("active", true))
		require.NoError(t, err)
		status, answer := app.login(idp)
		assert.Equal(t, 401, status, answer)
		assert.Contains(t, app.logs(), "login refused")
		assert.Contains(t, app.logs(), "older than the first login")
		assert.Contains(t, app.logs(), "_auth_issuers was not copied with the users")
		assert.Empty(t, app.issuers())
		assert.Len(t, app.users("corp"), 1)
	}
}

// Until the migration is applied, the answer says what is missing.
func TestOIDCWithoutTable(t *testing.T) {
	idp := oidctest.New(t)
	app := newOIDCApp(t, t.TempDir(), corp(idp, nil))
	rename := func(from, to string) {
		_, err := app.DB().Exec(t.Context(), "ALTER TABLE "+from+" RENAME TO "+to)
		require.NoError(t, err)
	}
	rename("_auth_issuers", "moved")
	status, answer := app.login(idp)
	assert.Equal(t, 503, status, answer)
	assert.Contains(t, answer, "migration")
	assert.Contains(t, app.logs(), "migration")
	assert.Empty(t, app.users("corp"))
	resp, body := app.browser().open("POST", "/api/auth/local/login", fs.Map{"login": "admin", "password": "admin-password"})
	assert.Equal(t, 200, resp.StatusCode, body)

	// The app does not have to start again.
	rename("moved", "_auth_issuers")
	status, answer = app.login(idp)
	assert.Equal(t, 200, status, answer)

	// Another error of the database is not about the migration.
	_, err := app.DB().Exec(t.Context(), "ALTER TABLE _auth_issuers RENAME COLUMN issuer TO moved")
	require.NoError(t, err)
	status, answer = app.login(idp)
	assert.Equal(t, 500, status, answer)
	assert.NotContains(t, answer, "column")
}

// The table does not exist for the API, plugins and the audit log.
func TestOIDCIssuersAreHidden(t *testing.T) {
	idp := oidctest.New(t)
	hooks := []string{}
	app := newOIDCApp(t, t.TempDir(), corp(idp, nil), func(config *fs.Config) {
		config.DBConfig = &db.Config{Driver: "sqlite", Name: config.Dir + "/test.db", LogQueries: true, Logger: config.Logger}
	})
	app.OnPreDBExec(func(_ context.Context, option *db.QueryOption) error {
		hooks = append(hooks, option.Query)
		return nil
	})
	app.OnPreDBQuery(func(_ context.Context, option *db.QueryOption) error {
		hooks = append(hooks, option.Query)
		return nil
	})
	app.OnPostDBCreate(func(_ context.Context, s *schema.Schema, _ *entity.Entity, _ any) error {
		hooks = append(hooks, s.Name)
		return nil
	})
	status, answer := app.login(idp)
	require.Equal(t, 200, status, answer)
	assert.Contains(t, strings.Join(hooks, "\n"), "user")
	assert.NotContains(t, strings.Join(hooks, "\n"), "_auth_issuer")
	for _, message := range app.log.All() {
		if strings.Contains(message.String(), "INSERT INTO `_auth_issuers`") {
			assert.NotContains(t, message.String(), idp.URL)
		}
	}

	_, body := app.browser().open("POST", "/api/auth/local/login", fs.Map{"login": "admin", "password": "admin-password"})
	root := app.browser()
	root.cookies["token"] = tokenOrMessage(t, body)
	for _, path := range []string{"/api/content/_auth_issuer", "/api/schema/_auth_issuer"} {
		resp, _ := root.open("GET", path, nil)
		assert.Contains(t, []int{400, 404}, resp.StatusCode, path)
	}
	for _, path := range []string{"/api/config", "/api/schema", "/docs/openapi.json"} {
		resp, body := root.open("GET", path, nil)
		assert.Equal(t, 200, resp.StatusCode, path)
		assert.NotContains(t, body, "_auth_issuer", path)
		assert.NotContains(t, body, "provider_issuer", path)
	}
	activities, err := db.Builder[*fs.Activity](app.DB()).Where(db.EQ("schema_name", "_auth_issuer")).Count(t.Context())
	require.NoError(t, err)
	assert.Zero(t, activities)
}

// Without a provider of this type, nothing asks for the table.
func TestIssuersWithoutOIDC(t *testing.T) {
	github := githubServer(t)
	app := newOIDCApp(t, t.TempDir(), &fs.AuthConfig{
		EnabledProviders: []string{"github"},
		Providers: map[string]fs.Map{"github": {
			"client_id": "id", "client_secret": "secret", "access_token_url": github, "user_info_url": github,
		}},
	}, func(config *fs.Config) {
		config.DBConfig = &db.Config{Driver: "sqlite", Name: config.Dir + "/test.db", LogQueries: true, Logger: config.Logger}
	})
	before := len(app.logs())
	browser := app.browser()
	resp, body := browser.open("GET", "/api/auth/github/login", nil)
	require.Equal(t, 302, resp.StatusCode, body)
	target, _ := codeOf(t, resp.Header.Get("Location"))
	resp, body = browser.open("GET", "/api/auth/github/callback?code=1&state="+url.QueryEscape(target.Query().Get("state")), nil)
	require.Equal(t, 200, resp.StatusCode, body)
	logs := app.logs()[before:]
	assert.Contains(t, logs, "INSERT INTO `users`")
	assert.NotContains(t, logs, "_auth_issuers")
}
