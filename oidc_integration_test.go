package fastschema_test

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/internal/oidctest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOIDCInTheBrowser signs in with the dash, a program and a native app.
func TestOIDCInTheBrowser(t *testing.T) {
	idp := oidctest.New(t)
	key := oidctest.RSAKey("key")
	idp.Keys(key)
	config := corp(idp, fs.Map{"native_client_ids": []string{"mobile"}})
	config.CLILogin = &fs.CLILoginConfig{Enabled: true}
	app := newOIDCApp(t, t.TempDir(), config)
	me := func(token string) string {
		browser := app.browser()
		browser.cookies["token"] = token
		resp, body := browser.open("GET", "/api/auth/me", nil)
		assert.Equal(t, http.StatusOK, resp.StatusCode, body)
		return body
	}

	browser := app.browser()
	resp, body := browser.signIn("corp", idp, "?web=1")
	require.Equal(t, http.StatusFound, resp.StatusCode, body)
	target, code := codeOf(t, resp.Header.Get("Location"))
	assert.Equal(t, "/dash/login", target.Path)
	resp, body = browser.open("POST", "/api/auth/exchange", fs.Map{"code": code})
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	user := me(tokenOrMessage(t, body))
	assert.Contains(t, user, `"username":"jane"`)
	assert.Contains(t, user, `"provider":"corp"`)
	assert.Contains(t, user, `"name":"User"`)

	challenge := sha256.Sum256([]byte("verifier"))
	resp, body = app.browser().open("POST", "/api/auth/cli/initiate", fs.Map{
		"redirect_uri": "http://127.0.0.1:5000/callback", "correlation": "abc",
		"code_challenge": base64.RawURLEncoding.EncodeToString(challenge[:]),
	})
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	carrier := strings.Split(strings.Split(body, `"carrier":"`)[1], `"`)[0]
	resp, body = app.browser().signIn("corp", idp, "?cli="+carrier)
	require.Equal(t, http.StatusFound, resp.StatusCode, body)
	target, code = codeOf(t, resp.Header.Get("Location"))
	assert.Equal(t, "127.0.0.1:5000", target.Host)
	assert.Equal(t, "abc", target.Query().Get("state"))
	resp, body = app.browser().open("POST", "/api/auth/exchange", fs.Map{"code": code, "code_verifier": "verifier"})
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	assert.Equal(t, user, me(tokenOrMessage(t, body)))

	token := key.Sign(idp.TokenClaims(map[string]any{"aud": "mobile"}))
	resp, body = app.browser().open("POST", "/api/auth/corp/verify_idtoken", fs.Map{"id_token": token})
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	assert.Equal(t, user, me(tokenOrMessage(t, body)))
	assert.Len(t, app.users("corp"), 1)

	// The callback without a cookie is a login that someone else started.
	resp, _ = app.browser().open("GET", "/api/auth/corp/login", nil)
	resp, body = app.browser().open("GET", idp.Authorize(t, resp.Header.Get("Location")).RequestURI(), nil)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, body)
}

func TestOIDCMethods(t *testing.T) {
	idp := oidctest.New(t)
	config := corp(idp, nil)
	config.EnabledProviders = append(config.EnabledProviders, "partner", "github")
	config.Providers["partner"] = oidcEntry(idp, fs.Map{"label": ""})
	config.Providers["github"] = fs.Map{"client_id": "id", "client_secret": "github-secret"}
	config.Providers["unused"] = oidcEntry(idp, nil)
	app := newOIDCApp(t, t.TempDir(), config)

	_, body := app.browser().open("GET", "/api/auth/methods", nil)
	assert.Contains(t, body, `"providers":["corp","partner","github"]`)
	assert.Contains(t, body, `"provider_labels":{"corp":"Example Inc.","partner":"partner"}`)
	resp, _ := app.browser().open("GET", "/api/auth/unused/login", nil)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)

	_, token := app.browser().open("POST", "/api/auth/local/login", fs.Map{"login": "admin", "password": "admin-password"})
	browser := app.browser()
	browser.cookies["token"] = tokenOrMessage(t, token)
	for _, path := range []string{"/api/config", "/docs/openapi.json"} {
		resp, content := browser.open("GET", path, nil)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		body += content
	}
	assert.Contains(t, body, "Available providers: corp, github, partner")
	assert.NotContains(t, body+app.logs(), oidctest.ClientSecret)

	// Another app in this process has its own providers.
	other := newOIDCApp(t, t.TempDir(), &fs.AuthConfig{
		EnabledProviders: []string{"other"}, Providers: map[string]fs.Map{"other": oidcEntry(idp, nil)},
	})
	_, body = other.browser().open("GET", "/api/auth/methods", nil)
	assert.Contains(t, body, `"providers":["other"]`)
	assert.NotContains(t, body, "corp")
	resp, _ = other.browser().open("GET", "/api/auth/corp/login", nil)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	assert.NotContains(t, fs.AuthProviders(), "corp")

	// Without a label, the answer is the one from before.
	plain := newOIDCApp(t, t.TempDir(), &fs.AuthConfig{})
	_, body = plain.browser().open("GET", "/api/auth/methods", nil)
	assert.NotContains(t, body, "provider_labels")
}

func TestOIDCConfigStopsTheStart(t *testing.T) {
	clearEnvs(t)
	idp := oidctest.New(t)
	for name, tt := range map[string]struct {
		provider string
		entry    fs.Map
		message  string
	}{
		"name of an existing provider": {"google", oidcEntry(idp, nil), "belongs to another provider"},
		"name of a route":              {"methods", oidcEntry(idp, nil), "belongs to another provider or route"},
		"no issuer":                    {"corp", oidcEntry(idp, fs.Map{"issuer": ""}), "issuer is not set"},
		"unknown type":                 {"corp", oidcEntry(idp, fs.Map{"type": "saml"}), "is not found"},
	} {
		t.Run(name, func(t *testing.T) {
			app, err := fastschema.New(&fs.Config{HideResourcesInfo: true, Dir: t.TempDir(), AuthConfig: &fs.AuthConfig{
				EnabledProviders: []string{tt.provider}, Providers: map[string]fs.Map{tt.provider: tt.entry},
			}})
			shutdownAfter(t, app)
			require.ErrorContains(t, err, tt.message)
			assert.NotContains(t, err.Error(), oidctest.ClientSecret)
		})
	}

	t.Run("from the environment", func(t *testing.T) {
		app := newOIDCApp(t, t.TempDir(), nil, func(*fs.Config) {
			t.Setenv("AUTH", `{"enabled_providers":["corp"],"disable_local_login":true,"providers":{"corp":{
				"type":"oidc","issuer":"`+idp.URL+`","client_id":"fastschema","client_secret":"the-client-secret","scopes":["openid","email"]}}}`)
		})
		status, token := app.login(idp)
		assert.Equal(t, http.StatusOK, status, token)
	})
}
