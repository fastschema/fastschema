package api_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/jwt"
	"github.com/fastschema/fastschema/pkg/utils"
	gojwt "github.com/golang-jwt/jwt/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Access tokens must stop working when the user logs out or is locked, long
// before they expire.
func TestAccessTokenRevocation(t *testing.T) {
	type tokens struct {
		Token        string `json:"token"`
		RefreshToken string `json:"refresh_token"`
	}

	for _, refresh := range []bool{true, false} {
		setup := func(t *testing.T) (*TestApp, func() tokens, func(string) int) {
			app := CreateTestApp(t)
			app.config.AuthConfig.EnableRefreshToken = refresh
			app.config.AuthConfig.TokenCheckCache = -1
			app.authService.Roles = func() []*fs.Role {
				return []*fs.Role{
					{ID: app.adminRoleID, Name: fs.RoleAdmin.Name, Root: true},
					{ID: app.userRoleID, Name: fs.RoleUser.Name, Permissions: []*fs.Permission{
						{Resource: "api.content.*", Value: "allow"},
					}},
				}
			}
			login := func() (result tokens) {
				resp, data := app.Post("/api/user/auth/local/login", map[string]any{"login": "user", "password": "user123"})
				require.Equal(t, 200, resp.Code)
				app.ParseData(data, &result)
				return result
			}
			status := func(token string) int {
				resp, _ := app.Get("/api/content/post", token)
				return resp.Code
			}
			return app, login, status
		}
		name := func(name string) string { return fmt.Sprintf("%s/refresh=%v", name, refresh) }

		t.Run(name("logout ends one session"), func(t *testing.T) {
			app, login, status := setup(t)
			first, second := login(), login()
			assert.Equal(t, 200, status(first.Token))
			body := map[string]any{}
			if refresh {
				body["refresh_token"] = first.RefreshToken
			}
			resp, _ := app.Post("/api/user/auth/logout", body, first.Token)
			assert.Equal(t, 200, resp.Code)
			assert.Equal(t, 401, status(first.Token))
			assert.Equal(t, 200, status(second.Token))
		})

		t.Run(name("logout without a body"), func(t *testing.T) {
			app, login, status := setup(t)
			first, second := login(), login()
			for _, contentType := range []string{"", "application/json"} {
				req := httptest.NewRequest("POST", "/api/user/auth/logout", nil)
				req.Header.Set("Authorization", "Bearer "+first.Token)
				if contentType != "" {
					req.Header.Set("Content-Type", contentType)
				}
				resp, _ := app.doRequest(req)
				assert.Equal(t, 200, resp.Code)
				assert.Equal(t, 401, status(first.Token))
			}
			assert.Equal(t, 200, status(second.Token))

			resp, _ := app.Post("/api/user/auth/logout", []string{"not an object"}, second.Token)
			assert.Equal(t, 400, resp.Code)
		})

		t.Run(name("logout everywhere"), func(t *testing.T) {
			app, login, status := setup(t)
			first, second := login(), login()
			resp, _ := app.Post("/api/logout-all", nil, first.Token)
			assert.Equal(t, 200, resp.Code)
			for _, token := range []string{first.Token, second.Token, utils.Must(oldAccessToken(app.normalUser, app.Key()))} {
				assert.Equal(t, 401, status(token))
			}
			assert.Equal(t, 200, status(login().Token), "a new login works right away")
			assert.Equal(t, 200, status(app.adminToken), "other users are not affected")
		})

		t.Run(name("locked and deleted users"), func(t *testing.T) {
			app, login, status := setup(t)
			token := login().Token
			users := func() *db.QueryBuilder[*fs.User] {
				return db.Builder[*fs.User](app.db).Where(db.EQ("id", app.normalUser.ID))
			}
			setActive := func(active bool) {
				_, err := users().Update(t.Context(), entity.New().Set("active", active))
				require.NoError(t, err)
			}
			setActive(false)
			for _, token := range []string{token, app.normalToken} {
				assert.Equal(t, 403, status(token))
				resp, data := app.Get("/api/user/auth/me", token)
				assert.False(t, resp.Code == 200 && len(data.Data) > 4, "a locked user is not signed in")
			}
			setActive(true)
			assert.Equal(t, 200, status(token))
			_, err := users().Delete(t.Context())
			require.NoError(t, err)
			assert.Equal(t, 401, status(token))
			assert.Equal(t, 401, status(app.normalToken))
		})

		t.Run(name("locked root user"), func(t *testing.T) {
			app, _, status := setup(t)
			assert.Equal(t, 200, status(app.adminToken))
			_, err := db.Builder[*fs.User](app.db).Where(db.EQ("id", app.adminUser.ID)).
				Update(t.Context(), entity.New().Set("active", false))
			require.NoError(t, err)
			assert.Equal(t, 403, status(app.adminToken))
		})

		t.Run(name("removed roles"), func(t *testing.T) {
			app, login, status := setup(t)
			app.config.AuthConfig.TokenCheckCache = 30
			// The hooks of fastschema.App.
			app.db.Config().Hooks = func() *db.Hooks {
				return &db.Hooks{PostDBUpdate: []db.PostDBUpdate{app.authService.TokenUpdateHook}}
			}
			tokens := []string{login().Token, app.normalToken}
			for _, token := range append(tokens, app.adminToken) {
				assert.Equal(t, 200, status(token))
			}
			_, err := db.Builder[*fs.User](app.db).Where(db.EQ("id", app.normalUser.ID)).
				Update(t.Context(), entity.New().Set("$clear", entity.New().Set("roles", true)))
			require.NoError(t, err)
			for _, token := range tokens {
				assert.Equal(t, 403, status(token))
			}

			// The same from the side of the role.
			_, err = db.Builder[*fs.Role](app.db).Where(db.EQ("id", app.adminRoleID)).
				Update(t.Context(), entity.New().Set("$clear", entity.New().Set("users", true)))
			require.NoError(t, err)
			assert.Equal(t, 403, status(app.adminToken))
		})

		t.Run(name("tokens without a session"), func(t *testing.T) {
			app, _, status := setup(t)
			// Issued by an older version or by the application.
			old := utils.Must(oldAccessToken(app.normalUser, app.Key()))
			assert.Equal(t, 200, status(old))
			_, err := db.Builder[*fs.User](app.db).Where(db.EQ("id", app.normalUser.ID)).
				Update(t.Context(), entity.New().Set("tokens_valid_after", time.Now().Add(time.Second)))
			require.NoError(t, err)
			assert.Equal(t, 401, status(old))
		})
	}

	t.Run("refresh and access tokens are not interchangeable", func(t *testing.T) {
		app := CreateTestApp(t)
		_, data := app.Post("/api/user/auth/local/login", map[string]any{"login": "admin", "password": "admin123"})
		var result tokens
		app.ParseData(data, &result)
		resp, _ := app.Get("/api/content/post", result.RefreshToken)
		assert.Equal(t, 401, resp.Code)
		resp, _ = app.Post("/api/user/auth/token/refresh", map[string]any{"refresh_token": result.Token})
		assert.Equal(t, 401, resp.Code)
	})

	t.Run("cache", func(t *testing.T) {
		app := CreateTestApp(t)
		login := func() (result tokens) {
			_, data := app.Post("/api/user/auth/local/login", map[string]any{"login": "admin", "password": "admin123"})
			app.ParseData(data, &result)
			return result
		}
		status := func(token string) int {
			resp, _ := app.Get("/api/content/post", token)
			return resp.Code
		}
		queries := 0
		app.db.Hooks().PreDBQuery = append(app.db.Hooks().PreDBQuery, func(_ context.Context, option *db.QueryOption) error {
			if option.Schema.Name == "session" || option.Schema.Name == "user" {
				queries++
			}
			return nil
		})

		first := login()
		queries = 0
		for range 5 {
			assert.Equal(t, 200, status(first.Token))
		}
		assert.LessOrEqual(t, queries, 2)

		// Requests that started before a refresh may still use the old token.
		resp, data := app.Post("/api/user/auth/token/refresh", map[string]any{"refresh_token": first.RefreshToken})
		assert.Equal(t, 200, resp.Code)
		var second tokens
		app.ParseData(data, &second)
		assert.Equal(t, 200, status(first.Token))
		assert.Equal(t, 200, status(second.Token))

		// Logging out clears the cache.
		resp, _ = app.Post("/api/user/auth/logout", map[string]any{}, second.Token)
		assert.Equal(t, 200, resp.Code)
		assert.Equal(t, 401, status(second.Token))
	})
}

func oldAccessToken(user *fs.User, key string) (string, error) {
	claims := map[string]any{"user": jwt.UserToJwtClaims(user), "exp": time.Now().Add(time.Hour).Unix()}
	return gojwt.NewWithClaims(gojwt.SigningMethodHS256, gojwt.MapClaims(claims)).SignedString([]byte(key))
}

func TestChangeOwnPassword(t *testing.T) {
	app := CreateTestApp(t)
	app.config.AuthConfig.EnableRefreshToken = true
	app.config.AuthConfig.TokenCheckCache = -1
	// The hooks of fastschema.App.
	app.db.Config().Hooks = func() *db.Hooks {
		return &db.Hooks{
			PreDBUpdate:  []db.PreDBUpdate{app.authService.PasswordChangeHook},
			PostDBUpdate: []db.PostDBUpdate{app.authService.TokenUpdateHook},
		}
	}
	login := func(password string) (string, int) {
		resp, data := app.Post("/api/user/auth/local/login", map[string]any{"login": "user", "password": password})
		if resp.Code != 200 {
			return "", resp.Code
		}
		token, _ := parseTokenResponse(data.Data)
		return token, resp.Code
	}
	const path = "/api/user/auth/local/password/change"
	body := map[string]any{"current_password": "user123", "new_password": "next-password", "confirm_password": "next-password"}

	resp, _ := app.Post(path, body)
	assert.Equal(t, 401, resp.Code)

	first, _ := login("user123")
	second, _ := login("user123")
	resp, _ = app.Post(path, body, first)
	require.Equal(t, 200, resp.Code)

	// Like after every change of a password, all sessions end.
	for _, token := range []string{first, second} {
		body["current_password"] = "next-password"
		resp, _ := app.Post(path, body, token)
		assert.Equal(t, 401, resp.Code)
	}
	_, status := login("user123")
	assert.NotEqual(t, 200, status)
	_, status = login("next-password")
	assert.Equal(t, 200, status)

}
