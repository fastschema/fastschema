package auth_test

import (
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/internal/oidctest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOIDCRefusesTokens sends ID tokens that are not for this login.
func TestOIDCRefusesTokens(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	key, stranger := oidctest.RSAKey("key-1"), oidctest.RSAKey("key-1")
	idp.Keys(key)
	provider := newOIDCProvider(t, idp, fs.Map{"native_client_ids": []string{"mobile"}})
	now := time.Now()
	with := func(changes map[string]any) func(map[string]any) string {
		return func(claims map[string]any) string {
			for name, value := range changes {
				if claims[name] = value; value == nil {
					delete(claims, name)
				}
			}
			return key.Sign(claims)
		}
	}

	tests := []struct {
		name   string
		create func(claims map[string]any) string
		log    string
		web    bool // the claim is only checked in a login with the browser
	}{
		{"no token", func(map[string]any) string { return "" }, "id_token", true},
		{"signature of another key", stranger.Sign, "signature", false},
		{"no signature", oidctest.Unsigned, "algorithm", false},
		{"HMAC with the public key", key.SignHMAC, "algorithm", false},
		{"changed content", func(claims map[string]any) string {
			token := key.Sign(claims)
			claims["sub"] = "admin"
			return oidctest.ReplaceClaims(token, claims)
		}, "signature", false},
		{"another issuer", with(map[string]any{"iss": "https://other.example.com"}), "issued by a different provider", false},
		{"no issuer", with(map[string]any{"iss": nil}), "issued by a different provider", false},
		{"another audience", with(map[string]any{"aud": "other"}), "audience", false},
		{"no audience", with(map[string]any{"aud": nil}), "audience", false},
		{"the audience of a mobile app", with(map[string]any{"aud": "mobile"}), "audience", true},
		{"more audiences without azp", with(map[string]any{"aud": []string{"other", oidctest.ClientID}}), "azp", false},
		{"another azp", with(map[string]any{"azp": "other"}), "azp", false},
		{"another azp and more audiences", with(map[string]any{"aud": []string{"other", oidctest.ClientID}, "azp": "other"}), "azp", false},
		{"azp is not a text", with(map[string]any{"azp": 1}), "azp", false},
		{"expired", with(map[string]any{"exp": now.Add(-2 * time.Minute).Unix()}), "expired", false},
		{"no exp", with(map[string]any{"exp": nil}), "expired", false},
		{"from the future", with(map[string]any{"iat": now.Add(2 * time.Minute).Unix()}), "iat", false},
		{"no iat", with(map[string]any{"iat": nil}), "iat", false},
		{"no sub", with(map[string]any{"sub": nil}), "sub", false},
		{"empty sub", with(map[string]any{"sub": " "}), "sub", false},
		{"sub is not a text", with(map[string]any{"sub": 7}), "claims", false},
		{"long sub", with(map[string]any{"sub": string(make([]byte, 256))}), "sub", false},
		{"sub with a control character", with(map[string]any{"sub": "user\x00"}), "sub", false},
		{"a second sub in capitals", with(map[string]any{"SUB": "admin"}), "SUB", false},
		{"a second audience in capitals", with(map[string]any{"aud": "other", "AUD": oidctest.ClientID}), "AUD", false},
		{"another nonce", with(map[string]any{"nonce": "other"}), "nonce", true},
		{"no nonce", with(map[string]any{"nonce": nil}), "nonce", true},
		{"another access token", with(map[string]any{"at_hash": oidctest.AccessTokenHash("other")}), "access token", true},
		{"at_hash is not a text", with(map[string]any{"at_hash": 1}), "claims", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			idp.IDToken(tt.create)
			browser := newOIDCBrowser()
			user, err := browser.signIn(t, provider, idp)
			assert.Nil(t, user)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "401", "the reason is only for the log")
			assert.Contains(t, browser.logs(), tt.log)
			if tt.web {
				return
			}

			browser = newOIDCBrowser()
			user, err = browser.verify(provider, tt.create(idp.TokenClaims(nil)))
			assert.Nil(t, user)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "401")
			assert.Contains(t, browser.logs(), tt.log)
		})
	}
}

// TestOIDCAcceptsTokens has the tokens that look like the ones above, but are valid.
func TestOIDCAcceptsTokens(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	provider := newOIDCProvider(t, idp, fs.Map{"native_client_ids": []string{"mobile"}})
	now := time.Now()
	for name, changes := range map[string]map[string]any{
		"default":             {},
		"clock is behind":     {"iat": now.Add(30 * time.Second).Unix()},
		"clock is ahead":      {"exp": now.Add(-30 * time.Second).Unix()},
		"azp is the client":   {"azp": oidctest.ClientID},
		"more audiences":      {"aud": []string{"other", oidctest.ClientID}, "azp": oidctest.ClientID},
		"hash of the token":   {"at_hash": oidctest.AccessTokenHash("the-access-token")},
		"sub in another form": {"sub": "auth0|5f7c8ec7c33c6c004bbafe82"},
		"unknown claim":       {"groups": []string{"admin"}, "address": map[string]any{"country": "NZ"}},
	} {
		t.Run(name, func(t *testing.T) {
			idp.IDToken(nil)
			browser := newOIDCBrowser()
			callback := browser.login(t, provider, idp)
			idp.Claims(changes)
			user, err := browser.callback(provider, callback)
			idp.Claims(map[string]any{"iat": nil, "exp": nil, "azp": nil, "aud": nil, "at_hash": nil, "groups": nil, "address": nil})
			require.NoError(t, err, browser.logs())
			assert.Equal(t, "corp", user.Provider)
			assert.NotEmpty(t, user.ProviderID)
		})
	}

	t.Run("native apps", func(t *testing.T) {
		key := oidctest.RSAKey("native")
		idp := oidctest.New(t)
		idp.Keys(key)
		provider := newOIDCProvider(t, idp, fs.Map{"native_client_ids": []string{"mobile"}})
		for name, changes := range map[string]map[string]any{
			"the client":            {},
			"a mobile client":       {"aud": "mobile"},
			"a server and a mobile": {"aud": oidctest.ClientID, "azp": "mobile"},
		} {
			browser := newOIDCBrowser()
			user, err := browser.verify(provider, key.Sign(idp.TokenClaims(changes)))
			require.NoError(t, err, name+browser.logs())
			assert.Equal(t, "user-1", user.ProviderID)
			assert.Equal(t, "jane@site.local", user.Email)
		}
		_, err := newOIDCBrowser().verify(provider, "")
		assert.ErrorContains(t, err, "id token is required")
	})
}
