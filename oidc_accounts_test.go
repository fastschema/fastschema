package fastschema_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/internal/oidctest"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOIDCAccounts(t *testing.T) {
	idp := oidctest.New(t)
	app := newOIDCApp(t, t.TempDir(), corp(idp, nil))
	person := func(claims map[string]any) { idp.Claims(claims) }
	login := func(status int) string {
		t.Helper()
		got, answer := app.login(idp)
		require.Equal(t, status, got, answer+app.logs())
		return answer
	}

	login(200)
	users := app.users("corp")
	require.Len(t, users, 1)
	assert.Equal(t, "user-1", users[0].ProviderID)
	assert.Equal(t, idp.URL, users[0].ProviderIssuer)
	assert.Equal(t, "jane@site.local", users[0].Email)

	// The sub is the identity, everything else can change.
	person(map[string]any{"email": "new@site.local", "preferred_username": "new"})
	login(200)
	require.Len(t, app.users("corp"), 1)
	assert.Equal(t, "jane@site.local", app.users("corp")[0].Email)

	// The same email is not the same person.
	person(map[string]any{"sub": "user-2", "email": "jane@site.local"})
	assert.Contains(t, login(401), "already have an account")
	person(map[string]any{"email": "ADMIN@site.local"})
	assert.Contains(t, login(401), "already have an account")
	person(map[string]any{"email_verified": false, "email": "admin@site.local"})
	login(200)
	users = app.users("corp")
	require.Len(t, users, 2)
	assert.Empty(t, users[1].Email, "an email that is not verified is not used")

	// A user name that is taken, twice.
	_, err := db.Create[*fs.User](context.Background(), app.DB(),
		entity.New().Set("username", "corp_user-4").Set("provider", "local").Set("active", true))
	require.NoError(t, err)
	for _, sub := range []string{"user-3", "user-4"} {
		person(map[string]any{"sub": sub, "email": nil, "preferred_username": "jane"})
		idp.UserInfo(map[string]any{"sub": sub})
		login(200)
	}
	users = app.users("corp")
	require.Len(t, users, 4)
	assert.Equal(t, "corp_user-3", users[2].Username)
	assert.True(t, strings.HasPrefix(users[3].Username, "corp_user-4_"), users[3].Username)

	_, err = db.Update[*fs.User](context.Background(), app.DB(),
		entity.New().Set("active", false), []*db.Predicate{db.EQ("provider_id", "user-4")})
	require.NoError(t, err)
	assert.Contains(t, login(401), "inactive")
}

// TestOIDCAnotherIssuer starts the app again with another provider under the same name.
func TestOIDCAnotherIssuer(t *testing.T) {
	first, second := oidctest.New(t), oidctest.New(t)
	dir := t.TempDir()
	app := newOIDCApp(t, dir, corp(first, nil))
	status, answer := app.login(first)
	require.Equal(t, 200, status, answer)
	created, err := db.Create[*fs.User](context.Background(), app.DB(),
		entity.New().Set("username", "old").Set("provider", "corp").Set("provider_id", "user-9").Set("active", true))
	require.NoError(t, err)

	other := newOIDCApp(t, dir, corp(second, nil))
	status, answer = other.login(second)
	assert.Equal(t, 401, status, "the same sub is another person")
	assert.NotContains(t, answer, first.URL)
	assert.Contains(t, other.logs(), first.URL)
	assert.Contains(t, other.logs(), second.URL)

	// An account without an issuer was not made by a login with OpenID Connect.
	second.Claims(map[string]any{"sub": "user-9"})
	status, _ = other.login(second)
	assert.Equal(t, 401, status)
	_, err = db.Update[*fs.User](context.Background(), other.DB(),
		entity.New().Set("provider_issuer", second.URL), []*db.Predicate{db.EQ("id", created.ID)})
	require.NoError(t, err)
	status, answer = other.login(second)
	assert.Equal(t, 200, status, answer)

	second.Claims(map[string]any{"sub": "user-10", "email": "other@site.local", "preferred_username": "other"})
	status, answer = other.login(second)
	assert.Equal(t, 200, status, answer)
}

func TestOIDCRegistration(t *testing.T) {
	idp := oidctest.New(t)
	config := corp(idp, nil)
	config.AdminEmails = []string{"boss@site.local"}
	config.Registration = &fs.RegistrationPolicy{AllowedEmailDomains: []string{"site.local"}, ReservedUsernames: []string{"root"}}
	var inputs []fs.RegistrationInput
	app := newOIDCApp(t, t.TempDir(), config)
	app.OnPreUserRegister(func(_ context.Context, in *fs.RegistrationInput) error {
		inputs = append(inputs, *in)
		if in.Username == "mallory" {
			return errors.BadRequest("not you")
		}
		in.Username += "-new"
		return nil
	})
	login := func(claims map[string]any) (int, string) {
		idp.Claims(claims)
		return app.login(idp)
	}

	status, answer := login(map[string]any{"sub": "1", "email": "boss@site.local", "email_verified": false})
	assert.Equal(t, http.StatusBadRequest, status, "an email that is not verified has no domain")
	assert.Contains(t, answer, "domain is not allowed")
	status, _ = login(map[string]any{"email": "boss@other.local", "email_verified": true})
	assert.Equal(t, http.StatusBadRequest, status)
	status, _ = login(map[string]any{"email": "a@site.local", "preferred_username": "root"})
	assert.Equal(t, http.StatusBadRequest, status)
	status, answer = login(map[string]any{"preferred_username": "mallory"})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Contains(t, answer, "not you")
	assert.Empty(t, app.users("corp"))

	status, answer = login(map[string]any{"preferred_username": "jane"})
	require.Equal(t, http.StatusOK, status, answer)
	status, answer = login(map[string]any{"sub": "2", "email": "Boss@site.local", "preferred_username": "boss"})
	require.Equal(t, http.StatusOK, status, answer)
	users := app.users("corp")
	require.Len(t, users, 2)
	assert.Equal(t, "jane-new", users[0].Username)
	assert.Equal(t, "User", users[0].Roles[0].Name)
	assert.Equal(t, "Admin", users[1].Roles[0].Name)
	assert.Equal(t, fs.RegistrationInput{
		Email: "a@site.local", Username: "jane", Provider: "corp", ProviderID: "1", IsOAuth: true,
	}, inputs[1])
}

// TestOIDCFirstLoginTwice has a person with two tabs. Both logins must work.
func TestOIDCFirstLoginTwice(t *testing.T) {
	idp := oidctest.New(t)
	app := newOIDCApp(t, t.TempDir(), corp(idp, nil))
	wg := sync.WaitGroup{}
	for range 8 {
		wg.Go(func() {
			status, answer := app.login(idp)
			assert.Equal(t, 200, status, answer)
		})
	}
	wg.Wait()
	assert.Len(t, app.users("corp"), 1)
}
