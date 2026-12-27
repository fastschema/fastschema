package auth_test

import (
	"strings"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/internal/oidctest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOIDCClaims(t *testing.T) {
	t.Parallel()
	assume := fs.Map{"assume_email_verified": true}
	jane := func(change func(user *fs.User)) *fs.User {
		user := &fs.User{
			Username: "jane", Email: "jane@site.local", FirstName: "Jane", LastName: "Doe",
			ProviderUsername: "jane", ProviderProfileImage: "https://site.local/jane.png",
		}
		change(user)
		return user
	}
	noEmail := jane(func(user *fs.User) { user.Email = "" })
	same := jane(func(*fs.User) {})
	tests := []struct {
		name     string
		settings fs.Map
		claims   map[string]any
		want     *fs.User
	}{
		{"verified", nil, nil, same},
		{"verified as a text", nil, map[string]any{"email_verified": "true"}, same},
		{"not verified", nil, map[string]any{"email_verified": false}, noEmail},
		{"not verified as a text", nil, map[string]any{"email_verified": "false"}, noEmail},
		{"verified in another form", nil, map[string]any{"email_verified": 1}, noEmail},
		{"verified as another text", nil, map[string]any{"email_verified": "yes"}, noEmail},
		{"nobody knows", nil, map[string]any{"email_verified": nil}, noEmail},
		{"nobody knows, but assumed", assume, map[string]any{"email_verified": nil}, same},
		{"not verified, but assumed", assume, map[string]any{"email_verified": false}, noEmail},
		{"not an email", nil, map[string]any{"email": "jane"}, noEmail},
		{"email is not a text", nil, map[string]any{"email": []string{"jane@site.local"}}, noEmail},
		{"other claims", fs.Map{
			"first_name_claim": "first", "last_name_claim": "last", "username_claim": "login", "picture_claim": "photo",
		}, map[string]any{"first": "J", "last": "D", "login": "jd", "photo": "https://site.local/jd.png"}, jane(func(user *fs.User) {
			user.FirstName, user.LastName, user.Username, user.ProviderUsername = "J", "D", "jd", "jd"
			user.ProviderProfileImage = "https://site.local/jd.png"
		})},
		{"no user name", nil, map[string]any{"preferred_username": nil}, jane(func(user *fs.User) {
			user.Username, user.ProviderUsername = "jane@site.local", ""
		})},
		{"no user name and no email", nil, map[string]any{"preferred_username": nil, "email": nil}, jane(func(user *fs.User) {
			user.Username, user.ProviderUsername, user.Email = "corp_user-1", "", ""
		})},
		{"user name is the email", nil, map[string]any{"preferred_username": "Jane@site.local"}, jane(func(user *fs.User) {
			user.Username, user.ProviderUsername = "Jane@site.local", "Jane@site.local"
		})},
		// Otherwise people could have an account with the address of someone else as its name.
		{"user name is an email that is not verified", nil, map[string]any{
			"preferred_username": "boss@site.local", "email": "boss@site.local", "email_verified": false,
		}, jane(func(user *fs.User) {
			user.Username, user.ProviderUsername, user.Email = "corp_user-1", "boss@site.local", ""
		})},
		{"user name is another email", nil, map[string]any{"preferred_username": "boss@site.local"}, jane(func(user *fs.User) {
			user.Username, user.ProviderUsername = "jane@site.local", "boss@site.local"
		})},
		{"names are too long or not a text", nil, map[string]any{
			"given_name": strings.Repeat("a", 256), "family_name": 1, "picture": "https://site.local/" + strings.Repeat("a", 256),
		}, jane(func(user *fs.User) {
			user.FirstName, user.LastName, user.ProviderProfileImage = "", "", ""
		})},
		{"picture is a script", nil, map[string]any{"picture": "javascript:alert(1)"}, jane(func(user *fs.User) {
			user.ProviderProfileImage = ""
		})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			idp := oidctest.New(t)
			idp.Claims(tt.claims)
			idp.UserInfo(map[string]any{"sub": "user-1"})
			want := *tt.want // other cases have the same one
			want.Provider, want.ProviderID, want.ProviderIssuer, want.Active = "corp", "user-1", idp.URL, true
			browser := newOIDCBrowser()
			user, err := browser.signIn(t, newOIDCProvider(t, idp, tt.settings), idp)
			require.NoError(t, err, browser.logs())
			assert.Equal(t, &want, user)
		})
	}
}

// TestOIDCUserInfo has a provider that does not put the profile into the ID token.
func TestOIDCUserInfo(t *testing.T) {
	t.Parallel()
	info := map[string]any{
		"sub": "user-1", "email": "info@site.local", "email_verified": true, "given_name": "Info", "preferred_username": "info",
	}
	start := func(t *testing.T, claims, info map[string]any) (*fs.User, *oidcBrowser, error) {
		t.Helper()
		idp := oidctest.New(t)
		idp.Claims(claims)
		idp.UserInfo(info)
		browser := newOIDCBrowser()
		user, err := browser.signIn(t, newOIDCProvider(t, idp, nil), idp)
		return user, browser, err
	}
	thin := map[string]any{"email": nil, "email_verified": nil, "given_name": nil, "preferred_username": nil}

	user, browser, err := start(t, thin, info)
	require.NoError(t, err, browser.logs())
	assert.Equal(t, "info@site.local", user.Email)
	assert.Equal(t, "Info", user.FirstName)
	assert.Equal(t, "Doe", user.LastName, "the ID token has it")
	assert.Equal(t, "info", user.Username)

	user, _, err = start(t, map[string]any{"email": nil}, info)
	require.NoError(t, err)
	assert.Equal(t, "jane", user.Username, "the ID token wins")

	// "email_verified" of the ID token says nothing about an email from somewhere else.
	user, _, err = start(t, map[string]any{"email": nil}, map[string]any{"sub": "user-1", "email": "info@site.local"})
	require.NoError(t, err)
	assert.Empty(t, user.Email)

	for name, info := range map[string]map[string]any{
		"another user": {"sub": "user-2", "email": "info@site.local", "email_verified": true},
		"no sub":       {"email": "info@site.local", "email_verified": true},
	} {
		_, browser, err = start(t, thin, info)
		assert.ErrorContains(t, err, "[401]", name)
		assert.Contains(t, browser.logs(), "sub", name)
	}
}
