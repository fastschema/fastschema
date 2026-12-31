package auth_test

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/internal/oidctest"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const discovery = "/.well-known/openid-configuration"

// answer replaces the answers of one path.
func answer(path string, handler http.HandlerFunc) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != path {
			return false
		}
		handler(w, r)
		return true
	}
}

func huge(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"issuer":"` + strings.Repeat("a", 2<<20) + `"}`))
}

func slow(_ http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body) // the server only sees after it that the client is gone
	select {
	case <-r.Context().Done():
	case <-time.After(10 * time.Second):
	}
}

// TestOIDCDiscoveryFails has providers whose answer can not be used. The login works as
// soon as the provider is right again.
func TestOIDCDiscoveryFails(t *testing.T) {
	t.Parallel()
	change := func(name string, value any) func(*oidctest.Provider) {
		return func(idp *oidctest.Provider) {
			idp.Discovery(func(document map[string]any) { document[name] = value })
		}
	}
	intercept := func(handler http.HandlerFunc) func(*oidctest.Provider) {
		return func(idp *oidctest.Provider) { idp.Intercept(answer(discovery, handler)) }
	}
	tests := []struct {
		name   string
		break_ func(*oidctest.Provider)
		log    string
	}{
		{"another issuer", change("issuer", "https://other.example.com"), "did not match"},
		{"issuer with a slash", func(idp *oidctest.Provider) { change("issuer", idp.URL+"/")(idp) }, "did not match"},
		{"endpoint without TLS", change("token_endpoint", "http://login.example.com/token"), "must use https"},
		{"login page without TLS", change("authorization_endpoint", "http://login.example.com/"), "must use https"},
		{"login page is a script", change("authorization_endpoint", "javascript://a/%0aalert(1)"), "must use https"},
		{"user info without TLS", change("userinfo_endpoint", "http://login.example.com/"), "must use https"},
		{"no keys", change("jwks_uri", ""), "jwks_uri"},
		{"redirect", intercept(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/other", http.StatusFound)
		}), "302"},
		{"not found", intercept(http.NotFound), "404"},
		{"huge", intercept(huge), "too large"},
		{"no JSON", intercept(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) }), "decode"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			idp := oidctest.New(t)
			tt.break_(idp)
			provider := newOIDCProvider(t, idp, nil)
			auth.SetOIDCLimits(provider, 500*time.Millisecond, 100*time.Millisecond, 0, time.Hour)
			browser := newOIDCBrowser()
			_, err := provider.Login(browser)
			assert.ErrorContains(t, err, "[503] Login with corp is not possible at the moment")
			assert.Empty(t, browser.location)
			assert.Contains(t, browser.logs(), tt.log)
			assert.Less(t, len(browser.logs()), 1000)

			idp.Discovery(nil)
			idp.Intercept(nil)
			time.Sleep(150 * time.Millisecond)
			_, err = newOIDCBrowser().signIn(t, provider, idp)
			assert.NoError(t, err)
			assert.Zero(t, idp.Requests("/other"))
		})
	}
}

// A provider that does not answer must not hold the login for longer than the limit.
func TestOIDCDiscoveryIsSlow(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	idp.Intercept(answer(discovery, slow))
	provider := newOIDCProvider(t, idp, nil)
	// All requests of a login together have twice the time of one request. The limit is
	// long enough to tell one from the other on a busy machine.
	const limit = 2 * time.Second
	auth.SetOIDCLimits(provider, limit, 100*time.Millisecond, 0, time.Hour)

	// The text of the error depends on which timer of the HTTP client is first.
	started := time.Now()
	err := auth.DiscoverOIDC(provider)
	var timeout net.Error
	require.ErrorAs(t, err, &timeout)
	assert.True(t, timeout.Timeout(), err)
	assert.GreaterOrEqual(t, time.Since(started), limit-100*time.Millisecond)
	assert.Less(t, time.Since(started), 2*limit-100*time.Millisecond)

	browser := newOIDCBrowser()
	_, err = provider.Login(browser)
	assert.ErrorContains(t, err, "[503] Login with corp is not possible at the moment")
	assert.Empty(t, browser.location)
	assert.Contains(t, browser.logs(), "the discovery at "+idp.URL+" failed")
	assert.Less(t, len(browser.logs()), 1000)

	idp.Intercept(nil)
	time.Sleep(150 * time.Millisecond)
	_, err = newOIDCBrowser().signIn(t, provider, idp)
	assert.NoError(t, err)
}

func TestOIDCDiscoveryIsLimited(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	idp.Intercept(answer(discovery, http.NotFound))
	provider := newOIDCProvider(t, idp, nil)
	logs := make(chan string, 20)
	wg := sync.WaitGroup{}
	for range cap(logs) {
		wg.Go(func() {
			browser := newOIDCBrowser()
			_, err := provider.Login(browser)
			assert.ErrorContains(t, err, "[503]")
			_, err = browser.verify(provider, "a.b.c")
			assert.ErrorContains(t, err, "[503]")
			logs <- browser.logs()
		})
	}
	wg.Wait()
	close(logs)
	assert.Equal(t, 1, idp.Requests(discovery))
	text := ""
	for log := range logs {
		text += log
	}
	assert.Equal(t, 1, strings.Count(text, "discovery"), "the log has one line for one attempt")
}

// TestOIDCAnswersAreLimited has a provider that breaks after the discovery.
func TestOIDCAnswersAreLimited(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/token", "/keys", "/userinfo"} {
		for name, handler := range map[string]http.HandlerFunc{
			"huge": huge, "slow": slow,
			"redirect": func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
			},
		} {
			t.Run(path+" "+name, func(t *testing.T) {
				t.Parallel()
				idp := oidctest.New(t)
				idp.Claims(map[string]any{"email": nil})
				idp.Intercept(answer(path, handler))
				provider := newOIDCProvider(t, idp, nil)
				auth.SetOIDCLimits(provider, 500*time.Millisecond, 0, 0, time.Hour)
				browser := newOIDCBrowser()
				started := time.Now()
				_, err := browser.signIn(t, provider, idp)
				assert.Error(t, err)
				assert.Less(t, time.Since(started), 5*time.Second)
				assert.NotEmpty(t, browser.logs())
				assert.Less(t, len(browser.logs()), 1000)
				assert.Zero(t, idp.Requests("/other"))
			})
		}
	}
}

// The keys are in the answer, but it is too large to read all of it.
func TestOIDCKeysAreTooLarge(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	key := oidctest.RSAKey("key")
	idp.Keys(key)
	size := atomic.Int64{}
	size.Store(1 << 10)
	idp.Intercept(answer("/keys", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"padding": strings.Repeat("a", int(size.Load())), "keys": []any{key.Public()},
		})
	}))
	verify := func() (string, error) {
		browser := newOIDCBrowser()
		_, err := browser.verify(newOIDCProvider(t, idp, nil), key.Sign(idp.TokenClaims(nil)))
		return browser.logs(), err
	}
	logs, err := verify()
	require.NoError(t, err, logs)
	size.Store(2 << 20)
	logs, err = verify()
	assert.ErrorContains(t, err, "[401]")
	assert.Contains(t, logs, "too large")
}

func TestOIDCKeysChange(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	first, second := oidctest.RSAKey("first"), oidctest.ECKey("second")
	idp.Keys(first)
	provider := newOIDCProvider(t, idp, nil)
	auth.SetOIDCLimits(provider, 5*time.Second, 0, 300*time.Millisecond, 800*time.Millisecond)
	verify := func(key *oidctest.Key) error {
		_, err := newOIDCBrowser().verify(provider, key.Sign(idp.TokenClaims(nil)))
		return err
	}
	require.NoError(t, verify(first))
	require.Equal(t, 1, idp.Requests("/keys"))

	// Made-up key IDs cause no more than one request in the time.
	idp.Keys(second, first)
	made := oidctest.RSAKey("made-up")
	wg := sync.WaitGroup{}
	for range 20 {
		wg.Go(func() { assert.Error(t, verify(made)) })
	}
	wg.Wait()
	assert.LessOrEqual(t, idp.Requests("/keys"), 2)
	assert.NoError(t, verify(first), "a known key works meanwhile")

	time.Sleep(350 * time.Millisecond)
	assert.NoError(t, verify(second), "the new key is loaded")
	assert.NoError(t, verify(first))

	// A key that the provider has removed stops working.
	idp.Keys(second)
	time.Sleep(900 * time.Millisecond)
	assert.NoError(t, verify(second))
	time.Sleep(350 * time.Millisecond)
	assert.Error(t, verify(first))
}

// Anyone can send tokens with unknown keys, so each of them must only write a short line.
func TestOIDCLogOfUnknownKeys(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	provider := newOIDCProvider(t, idp, nil)
	token := oidctest.RSAKey("made-up").Sign(idp.TokenClaims(nil))
	_, err := newOIDCBrowser().verify(provider, token)
	require.ErrorContains(t, err, "[401]")
	require.Equal(t, 1, idp.Requests("/keys"))

	// The library can give the last answer to another token for a moment.
	const reason = "the keys were requested a moment ago"
	var browser *oidcBrowser
	for end := time.Now().Add(4 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		browser = newOIDCBrowser()
		_, err = browser.verify(provider, token)
		require.ErrorContains(t, err, "[401]")
		if strings.Contains(browser.logs(), reason) {
			break
		}
	}
	assert.Equal(t, 1, idp.Requests("/keys"))
	assert.Contains(t, browser.logs(), reason)
	assert.NotContains(t, browser.logs(), idp.URL)
	assert.Less(t, len(browser.logs()), 140)
}
