package fastschema_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/internal/oidctest"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	toolservice "github.com/fastschema/fastschema/services/tool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// oidcApp is a complete app that people can sign in to.
type oidcApp struct {
	*fastschema.App

	t      *testing.T
	server *restfulresolver.Server
	log    *logger.MockLogger
}

func oidcEntry(idp *oidctest.Provider, settings fs.Map) fs.Map {
	entry := fs.Map{
		"type": "oidc", "issuer": idp.URL, "label": "Example Inc.",
		"client_id": oidctest.ClientID, "client_secret": oidctest.ClientSecret,
	}
	for name, value := range settings {
		entry[name] = value
	}
	return entry
}

func newOIDCApp(t *testing.T, dir string, authConfig *fs.AuthConfig, change ...func(config *fs.Config)) *oidcApp {
	t.Helper()
	clearEnvs(t)
	log := logger.CreateMockLogger(true)
	config := &fs.Config{
		HideResourcesInfo: true, Dir: dir, Logger: log, AuthConfig: authConfig, BaseURL: "http://localhost:8000",
	}
	for _, change := range change {
		change(config)
	}
	app, err := fastschema.New(config)
	require.NoError(t, err)
	shutdownAfter(t, app)
	token, err := app.GetSetupToken(context.Background())
	require.NoError(t, err)
	if token != "" {
		require.NoError(t, toolservice.Setup(context.Background(), app.DB(), log, "admin", "admin@site.local", "admin-password"))
		require.NoError(t, app.UpdateCache(context.Background()))
	}
	require.NoError(t, app.Resources().Init())

	return &oidcApp{App: app, t: t, log: log, server: restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: app.Resources(), Logger: log,
	}).Server()}
}

// corp is the config of an app with the provider "corp".
func corp(idp *oidctest.Provider, settings fs.Map) *fs.AuthConfig {
	return &fs.AuthConfig{
		EnabledProviders: []string{"corp"},
		Providers:        map[string]fs.Map{"corp": oidcEntry(idp, settings)},
	}
}

type webBrowser struct {
	app     *oidcApp
	cookies map[string]string
}

func (a *oidcApp) browser() *webBrowser {
	return &webBrowser{app: a, cookies: map[string]string{}}
}

// open sends a request with the cookies of the browser. It returns the body of the answer.
func (b *webBrowser) open(method, target string, body any) (*http.Response, string) {
	t := b.app.t
	t.Helper()
	data, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(method, target, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	for name, value := range b.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	resp, err := b.app.server.Test(req, -1)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	content, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	for _, cookie := range resp.Cookies() {
		if b.cookies[cookie.Name] = cookie.Value; cookie.Value == "" {
			delete(b.cookies, cookie.Name)
		}
	}

	return resp, string(content)
}

// signIn logs in at the provider. It returns the answer of the callback.
func (b *webBrowser) signIn(name string, idp *oidctest.Provider, query string) (*http.Response, string) {
	b.app.t.Helper()
	resp, body := b.open("GET", "/api/auth/"+name+"/login"+query, nil)
	require.Equal(b.app.t, http.StatusFound, resp.StatusCode, body)
	callback := idp.Authorize(b.app.t, resp.Header.Get("Location"))
	return b.open("GET", callback.RequestURI(), nil)
}

// login signs in without the dash. It returns the status and the token or the message.
func (a *oidcApp) login(idp *oidctest.Provider) (int, string) {
	a.t.Helper()
	resp, body := a.browser().signIn("corp", idp, "")
	return resp.StatusCode, tokenOrMessage(a.t, body)
}

func tokenOrMessage(t *testing.T, body string) string {
	t.Helper()
	answer := struct {
		Data  struct{ Token string }
		Token string
		Error struct{ Message string }
	}{}
	require.NoError(t, json.Unmarshal([]byte(body), &answer), body)
	return answer.Data.Token + answer.Token + answer.Error.Message
}

func (a *oidcApp) users(provider string) []*fs.User {
	a.t.Helper()
	users, err := db.Builder[*fs.User](a.DB()).Where(db.EQ("provider", provider)).
		Select("id", "username", "email", "provider", "provider_id", "provider_username", "active", "roles").
		Get(context.Background())
	require.NoError(a.t, err)
	return users
}

func (a *oidcApp) logs() string {
	text := strings.Builder{}
	for _, message := range a.log.All() {
		text.WriteString(message.String() + "\n")
	}
	return text.String()
}

func codeOf(t *testing.T, location string) (*url.URL, string) {
	t.Helper()
	target, err := url.Parse(location)
	require.NoError(t, err)
	if code := target.Query().Get("code"); code != "" {
		return target, code
	}
	return target, strings.TrimPrefix(target.Fragment, "code=")
}

// githubServer answers all requests of the login with GitHub.
func githubServer(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "token", "id": 7, "login": "octo"})
	}))
	t.Cleanup(server.Close)
	return server.URL
}
