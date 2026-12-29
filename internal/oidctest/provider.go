// Package oidctest has an OpenID Connect provider for tests. Every answer can be
// changed, so that a test can play a provider or an attacker that breaks the rules.
package oidctest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"
)

const (
	ClientID     = "fastschema"
	ClientSecret = "the-client-secret"
)

// Grant is what the provider remembers about a login until the code is used.
type Grant struct {
	Nonce       string
	Challenge   string
	RedirectURI string
	Scope       string
}

// Provider is a provider that signs everyone in as the user of Claims.
type Provider struct {
	URL string

	mu       sync.Mutex
	codes    map[string]Grant
	logins   int
	requests map[string]int
	forms    []url.Values
	keys     []*Key

	claims    map[string]any
	userInfo  map[string]any
	discovery func(document map[string]any)
	idToken   func(claims map[string]any) string
	intercept func(w http.ResponseWriter, r *http.Request) bool
}

// New starts a provider with one RSA key. It stops with the test.
func New(tb testing.TB) *Provider {
	tb.Helper()
	p := &Provider{
		codes:    map[string]Grant{},
		requests: map[string]int{},
		keys:     []*Key{RSAKey("key-1")},
		claims: map[string]any{
			"sub": "user-1", "email": "jane@site.local", "email_verified": true,
			"given_name": "Jane", "family_name": "Doe", "preferred_username": "jane",
			"picture": "https://site.local/jane.png",
		},
	}
	server := httptest.NewServer(http.HandlerFunc(p.serve))
	tb.Cleanup(server.Close)
	p.URL = server.URL

	return p
}

// Set changes the provider while it runs.
func (p *Provider) Set(change func(p *Provider)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change(p)
}

// Claims replaces claims of the user. A nil value removes a claim.
func (p *Provider) Claims(claims map[string]any) {
	p.Set(func(p *Provider) { merge(p.claims, claims) })
}

// UserInfo sets the answer of the userinfo endpoint.
func (p *Provider) UserInfo(claims map[string]any) {
	p.Set(func(p *Provider) { p.userInfo = claims })
}

// Discovery changes the discovery document.
func (p *Provider) Discovery(change func(document map[string]any)) {
	p.Set(func(p *Provider) { p.discovery = change })
}

// IDToken replaces how the ID token of a login is made. Nil restores the default.
func (p *Provider) IDToken(create func(claims map[string]any) string) {
	p.Set(func(p *Provider) { p.idToken = create })
}

// Intercept answers requests instead of the provider if it returns true.
func (p *Provider) Intercept(handler func(w http.ResponseWriter, r *http.Request) bool) {
	p.Set(func(p *Provider) { p.intercept = handler })
}

// Keys replaces the published keys. The first one signs the tokens.
func (p *Provider) Keys(keys ...*Key) {
	p.Set(func(p *Provider) { p.keys = keys })
}

// Requests returns how often a path was requested.
func (p *Provider) Requests(path string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.requests[path]
}

// TokenForms returns the forms that were sent to the token endpoint.
func (p *Provider) TokenForms() []url.Values {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]url.Values{}, p.forms...)
}

// Authorize is a login at the provider. It returns the URL of the callback, to which
// the browser is sent.
func (p *Provider) Authorize(tb testing.TB, location string) *url.URL {
	tb.Helper()
	target, err := url.Parse(location)
	if err != nil {
		tb.Fatal(err)
	}
	query := target.Query()
	code := ""
	p.Set(func(p *Provider) {
		p.logins++
		code = "code-" + strconv.Itoa(p.logins)
		p.codes[code] = Grant{
			Nonce: query.Get("nonce"), Challenge: query.Get("code_challenge"),
			RedirectURI: query.Get("redirect_uri"), Scope: query.Get("scope"),
		}
	})
	callback, err := url.Parse(query.Get("redirect_uri"))
	if err != nil {
		tb.Fatal(err)
	}
	callback.RawQuery = url.Values{"code": {code}, "state": {query.Get("state")}}.Encode()

	return callback
}

// TokenClaims returns the claims of a valid ID token without a nonce.
func (p *Provider) TokenClaims(changes map[string]any) map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tokenClaims(changes)
}

func (p *Provider) tokenClaims(changes map[string]any) map[string]any {
	now := time.Now()
	claims := map[string]any{
		"iss": p.URL, "aud": ClientID, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
	}
	merge(claims, p.claims)
	merge(claims, changes)

	return claims
}

func (p *Provider) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.requests[r.URL.Path]++
	intercept := p.intercept
	p.mu.Unlock()
	// Without the lock, because a slow answer must not stop the others.
	if intercept != nil && intercept(w, r) {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		document := map[string]any{
			"issuer":                                p.URL,
			"authorization_endpoint":                p.URL + "/authorize",
			"token_endpoint":                        p.URL + "/token",
			"jwks_uri":                              p.URL + "/keys",
			"userinfo_endpoint":                     p.URL + "/userinfo",
			"id_token_signing_alg_values_supported": []string{"RS256", "HS256", "none"},
		}
		if p.discovery != nil {
			p.discovery(document)
		}
		writeJSON(w, http.StatusOK, document)
	case "/keys":
		keys := []any{}
		for _, key := range p.keys {
			keys = append(keys, key.Public())
		}
		writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
	case "/token":
		p.token(w, r)
	case "/userinfo":
		if p.userInfo == nil || r.Header.Get("Authorization") != "Bearer the-access-token" {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_token"})
			return
		}
		writeJSON(w, http.StatusOK, p.userInfo)
	default:
		http.NotFound(w, r)
	}
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	p.forms = append(p.forms, r.PostForm)
	if id, secret, ok := r.BasicAuth(); ok && (id != ClientID || secret != ClientSecret) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_client"})
		return
	}

	code := r.PostForm.Get("code")
	grant, ok := p.codes[code]
	delete(p.codes, code)
	verifier := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !ok || base64.RawURLEncoding.EncodeToString(verifier[:]) != grant.Challenge ||
		r.PostForm.Get("redirect_uri") != grant.RedirectURI {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
		return
	}

	claims := p.tokenClaims(map[string]any{"nonce": grant.Nonce})
	answer := map[string]any{"access_token": "the-access-token", "token_type": "Bearer", "expires_in": 300}
	if p.idToken != nil {
		if token := p.idToken(claims); token != "" {
			answer["id_token"] = token
		}
	} else {
		answer["id_token"] = p.keys[0].Sign(claims)
	}
	writeJSON(w, http.StatusOK, answer)
}

func merge(target, changes map[string]any) {
	maps.Copy(target, changes)
	maps.DeleteFunc(target, func(_ string, value any) bool { return value == nil })
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}
