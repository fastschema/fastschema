package auth_test

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/internal/oidctest"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/stretchr/testify/require"
)

const (
	oidcKey      = "0123456789abcdef0123456789abcdef"
	oidcCallback = "http://localhost:8000/api/auth/corp/callback"
)

// oidcBrowser is a browser with its cookies, and the context of its current request.
type oidcBrowser struct {
	fs.Context
	args     map[string]string
	cookies  map[string]string
	written  []*fs.Cookie
	location string
	log      *logger.MockLogger
}

func newOIDCBrowser() *oidcBrowser {
	return &oidcBrowser{cookies: map[string]string{}, log: logger.CreateMockLogger(true)}
}

func (b *oidcBrowser) Logger() logger.Logger               { return b.log }
func (b *oidcBrowser) Arg(name string, _ ...string) string { return b.args[name] }
func (b *oidcBrowser) Redirect(location string) error      { b.location = location; return nil }
func (b *oidcBrowser) Cookie(name string, values ...*fs.Cookie) string {
	for _, cookie := range values {
		b.written = append(b.written, cookie)
		b.cookies[name] = cookie.Value
	}
	return b.cookies[name]
}

func (b *oidcBrowser) logs() string {
	text := strings.Builder{}
	for _, message := range b.log.All() {
		text.WriteString(message.String() + "\n")
	}
	return text.String()
}

// login starts a login and signs in at the provider. It returns the callback.
func (b *oidcBrowser) login(t *testing.T, provider *auth.OIDCAuthProvider, idp *oidctest.Provider) *url.URL {
	t.Helper()
	b.args = map[string]string{"auth_state": "state-" + time.Now().String()}
	_, err := provider.Login(b)
	require.NoError(t, err)
	return idp.Authorize(t, b.location)
}

func (b *oidcBrowser) callback(provider *auth.OIDCAuthProvider, callback *url.URL) (*fs.User, error) {
	b.args = map[string]string{}
	for name, values := range callback.Query() {
		b.args[name] = values[0]
	}
	return provider.Callback(b)
}

func (b *oidcBrowser) signIn(t *testing.T, provider *auth.OIDCAuthProvider, idp *oidctest.Provider) (*fs.User, error) {
	t.Helper()
	return b.callback(provider, b.login(t, provider, idp))
}

func (b *oidcBrowser) verify(provider *auth.OIDCAuthProvider, token string) (*fs.User, error) {
	b.args = map[string]string{}
	return provider.VerifyIDToken(b, fs.IDToken{IDToken: token})
}

// newOIDCProvider creates the provider "corp" for a fake one, with other settings.
func newOIDCProvider(t *testing.T, idp *oidctest.Provider, settings fs.Map) *auth.OIDCAuthProvider {
	t.Helper()
	config := fs.Map{
		"type": "oidc", "issuer": idp.URL,
		"client_id": oidctest.ClientID, "client_secret": oidctest.ClientSecret,
	}
	for name, value := range settings {
		config[name] = value
	}
	provider, err := auth.NewOIDCAuthProvider("corp", config, oidcCallback, func() string { return oidcKey })
	require.NoError(t, err)
	return provider
}
