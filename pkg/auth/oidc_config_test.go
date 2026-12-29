package auth_test

import (
	"strings"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOIDCConfig(t *testing.T) {
	fs.RegisterAuthProviderMaker("registered-in-go", func(fs.Map, string) (fs.AuthProvider, error) { return nil, nil })
	fs.RegisterAuthProviderMaker("Own", func(fs.Map, string) (fs.AuthProvider, error) { return nil, nil })
	config, err := auth.ParseOIDCConfig("corp-1", fs.Map{"type": "oidc", "issuer": "https://login.example.com/realms/a", "client_id": "id"})
	require.NoError(t, err)
	assert.Equal(t, "corp-1", config.Label)
	assert.Equal(t, []string{"openid", "email", "profile"}, []string(config.Scopes))
	assert.Equal(t, "preferred_username", config.UsernameClaim)

	config, err = auth.ParseOIDCConfig("corp", fs.Map{
		"type": "oidc", "issuer": "https://login.example.com", "client_id": "id", "label": "Example Inc.", "scopes": "openid  groups",
	})
	require.NoError(t, err)
	assert.Equal(t, "Example Inc.", config.Label)
	assert.Equal(t, []string{"openid", "groups"}, []string(config.Scopes))

	for _, tt := range []struct {
		name, provider string
		change         fs.Map
		message        string
	}{
		{"capital letters", "Corp", nil, "lower case"},
		{"slash", "a/b", nil, "lower case"},
		{"empty", "", nil, "lower case"},
		{"underscore", "a_b", nil, "lower case"},
		{"existing provider", "google", nil, "belongs to another"},
		{"local", "local", nil, "belongs to another"},
		{"otp", "otp", nil, "belongs to another"},
		{"provider of the app", "registered-in-go", nil, "belongs to another"},
		{"provider of the app in other case", "own", nil, `differs from the provider "Own" only in upper and lower case`},
		{"route", "methods", nil, "belongs to another"},
		{"route of the command line", "cli", nil, "belongs to another"},
		{"no issuer", "corp", fs.Map{"issuer": ""}, "issuer is not set"},
		{"no client", "corp", fs.Map{"client_id": nil}, "client_id is not set"},
		{"issuer is no URL", "corp", fs.Map{"issuer": "login.example.com"}, "must be a URL"},
		{"issuer with a password", "corp", fs.Map{"issuer": "https://a:hidden@b.example.com"}, "without a user"},
		{"issuer with a query", "corp", fs.Map{"issuer": "https://a.example.com?b=c"}, "query"},
		{"issuer with the path of the discovery", "corp",
			fs.Map{"issuer": "https://a.example.com/.well-known/openid-configuration"}, "must not contain"},
		{"issuer is too long", "corp", fs.Map{"issuer": "https://a.example.com/" + strings.Repeat("a", 234)}, "255"},
		{"previous issuer is the issuer", "corp", fs.Map{"previous_issuer": "https://login.example.com"}, "previous_issuer"},
		{"no TLS", "corp", fs.Map{"issuer": "http://a.example.com"}, "allow_http"},
		{"no TLS in the own network", "corp", fs.Map{"issuer": "http://10.0.0.1"}, "allow_http"},
		{"no TLS with IPv6", "corp", fs.Map{"issuer": "http://[fd00::1]"}, "allow_http"},
		{"another scheme", "corp", fs.Map{"issuer": "ftp://a.example.com", "allow_http": true}, "https"},
		{"typing error", "corp", fs.Map{"client-secret": "hidden"}, "client-secret"},
		{"wrong type", "corp", fs.Map{"client_secret": 5}, "client_secret"},
		{"wrong scopes", "corp", fs.Map{"scopes": 5}, "scopes"},
		{"scopes without openid", "corp", fs.Map{"scopes": []string{"email"}}, "openid"},
		{"empty client of an app", "corp", fs.Map{"native_client_ids": []string{""}}, "native_client_ids"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			entry := fs.Map{"type": "oidc", "issuer": "https://login.example.com", "client_id": "id", "client_secret": "hidden"}
			for name, value := range tt.change {
				entry[name] = value
			}
			_, err := auth.ParseOIDCConfig(tt.provider, entry)
			require.ErrorContains(t, err, tt.message)
			assert.NotContains(t, err.Error(), "hidden")
		})
	}

	longest := "https://a.example.com/" + strings.Repeat("a", 233)
	for _, issuer := range []string{longest, "http://localhost:8080", "http://127.0.0.1:8080", "http://[::1]:8080"} {
		_, err := auth.ParseOIDCConfig("corp", fs.Map{"type": "oidc", "issuer": issuer, "client_id": "id"})
		assert.NoError(t, err, issuer)
	}
	_, err = auth.ParseOIDCConfig("corp", fs.Map{"type": "oidc", "issuer": "http://idp:8080", "client_id": "id", "allow_http": true})
	assert.NoError(t, err)
}
