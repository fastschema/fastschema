package fastschema_test

import (
	"context"
	"net/http"
	"net/url"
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
	status, answer = login(map[string]any{"email": "a@site.local", "preferred_username": "mallory"})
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

	// Nobody can choose a reserved name, but the person must be able to log in.
	status, answer = login(map[string]any{"sub": "3", "email": "c@site.local", "preferred_username": " Root "})
	require.Equal(t, http.StatusOK, status, answer)
	assert.Equal(t, "corp_3", inputs[3].Username)
	users = app.users("corp")
	require.Len(t, users, 3)
	assert.Equal(t, "corp_3-new", users[2].Username)
	assert.Equal(t, "Root", users[2].ProviderUsername)
}

// Only providers with OpenID Connect replace a reserved name. The others refuse it.
func TestReservedUsernameWithoutOIDC(t *testing.T) {
	github := githubServer(t)
	app := newOIDCApp(t, t.TempDir(), &fs.AuthConfig{
		EnabledProviders: []string{"github"},
		Providers: map[string]fs.Map{"github": {
			"client_id": "id", "client_secret": "secret", "access_token_url": github, "user_info_url": github,
		}},
		Registration: &fs.RegistrationPolicy{ReservedUsernames: []string{"Octo"}},
	})
	browser := app.browser()
	resp, body := browser.open("GET", "/api/auth/github/login", nil)
	require.Equal(t, 302, resp.StatusCode, body)
	target, _ := codeOf(t, resp.Header.Get("Location"))
	resp, body = browser.open("GET", "/api/auth/github/callback?code=1&state="+url.QueryEscape(target.Query().Get("state")), nil)
	assert.Equal(t, 400, resp.StatusCode, body)
	assert.Empty(t, app.users("github"))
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

// TestOIDCFirstLoginAtTheSameTime has two logins that both find no account.
func TestOIDCFirstLoginAtTheSameTime(t *testing.T) {
	idp := oidctest.New(t)
	app := newOIDCApp(t, t.TempDir(), corp(idp, nil))
	both := sync.WaitGroup{}
	both.Add(2)
	app.OnPreUserRegister(func(context.Context, *fs.RegistrationInput) error {
		both.Done()
		both.Wait()
		return nil
	})
	wg := sync.WaitGroup{}
	for range 2 {
		wg.Go(func() {
			status, answer := app.login(idp)
			assert.Equal(t, 200, status, answer)
		})
	}
	wg.Wait()
	assert.Len(t, app.users("corp"), 1)
}
