package api_test

import (
	"encoding/json"
	"net"
	"testing"
	"time"

	fhws "github.com/fasthttp/websocket"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A websocket is authorized when it is opened. It must not deliver events after
// the login ended or the permission was removed.
func TestRealtimeSubscriptionEnds(t *testing.T) {
	type tokens struct {
		Token        string `json:"token"`
		RefreshToken string `json:"refresh_token"`
	}
	permissions := func(resources ...string) []*fs.Permission {
		return utils.Map(resources, func(resource string) *fs.Permission {
			return &fs.Permission{Resource: resource, Value: "allow"}
		})
	}

	for name, tt := range map[string]struct {
		query string
		end   func(t *testing.T, app *TestApp, tokens tokens, role *fs.Role)
		stays bool
	}{
		"nothing happens": {end: func(*testing.T, *TestApp, tokens, *fs.Role) {}, stays: true},
		"logout": {end: func(t *testing.T, app *TestApp, tokens tokens, _ *fs.Role) {
			resp, _ := app.Post("/api/user/auth/logout", map[string]any{}, tokens.Token)
			require.Equal(t, 200, resp.Code)
		}},
		"refresh": {stays: true, end: func(t *testing.T, app *TestApp, tokens tokens, _ *fs.Role) {
			for range 2 {
				resp, data := app.Post("/api/user/auth/token/refresh", map[string]any{"refresh_token": tokens.RefreshToken})
				require.Equal(t, 200, resp.Code)
				app.ParseData(data, &tokens)
			}
		}},
		"logout after a refresh": {end: func(t *testing.T, app *TestApp, tokens tokens, _ *fs.Role) {
			resp, data := app.Post("/api/user/auth/token/refresh", map[string]any{"refresh_token": tokens.RefreshToken})
			require.Equal(t, 200, resp.Code)
			app.ParseData(data, &tokens)
			resp, _ = app.Post("/api/user/auth/logout", map[string]any{}, tokens.Token)
			require.Equal(t, 200, resp.Code)
		}},
		"deactivated user": {end: func(t *testing.T, app *TestApp, _ tokens, _ *fs.Role) {
			_, err := db.Builder[*fs.User](app.db).Where(db.EQ("id", app.normalUser.ID)).
				Update(t.Context(), entity.New().Set("active", false))
			require.NoError(t, err)
		}},
		"removed role": {end: func(t *testing.T, app *TestApp, _ tokens, _ *fs.Role) {
			_, err := db.Builder[*fs.User](app.db).Where(db.EQ("id", app.normalUser.ID)).
				Update(t.Context(), entity.New().Set("$clear", entity.New().Set("roles", true)))
			require.NoError(t, err)
		}},
		"removed permission": {end: func(_ *testing.T, _ *TestApp, _ tokens, role *fs.Role) {
			role.Permissions = permissions("api.content.*")
		}},
		"removed permission of a relation": {
			query: "&select=title,categories",
			end: func(_ *testing.T, _ *TestApp, _ tokens, role *fs.Role) {
				role.Permissions = permissions("api.realtime.*", "api.content.post.*")
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			app := CreateTestApp(t)
			role := &fs.Role{ID: app.userRoleID, Name: fs.RoleUser.Name, Permissions: permissions("api.realtime.*", "api.content.*")}
			app.authService.Roles = func() []*fs.Role { return []*fs.Role{role} }
			// The hooks of fastschema.App.
			app.db.Config().Hooks = func() *db.Hooks {
				return &db.Hooks{
					PostDBCreate: []db.PostDBCreate{app.realtime.ContentCreateHook},
					PostDBUpdate: []db.PostDBUpdate{app.authService.TokenUpdateHook, app.realtime.ContentUpdateHook},
					PostDBDelete: []db.PostDBDelete{app.authService.TokenDeleteHook},
				}
			}

			listener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			go func() { _ = app.server.Listener(listener) }()
			defer func() { assert.NoError(t, app.server.Shutdown()) }()

			var login tokens
			resp, data := app.Post("/api/user/auth/local/login", map[string]any{"login": "user", "password": "user123"})
			require.Equal(t, 200, resp.Code)
			app.ParseData(data, &login)

			dialer := &fhws.Dialer{Subprotocols: []string{"Authorization", login.Token}}
			conn, wsResp, err := dialer.Dial("ws://"+listener.Addr().String()+"/api/realtime/content?schema=post"+tt.query, nil)
			require.NoError(t, err)
			require.NoError(t, wsResp.Body.Close())
			defer func() { _ = conn.Close() }()
			require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))
			require.NoError(t, conn.WriteMessage(fhws.TextMessage, []byte("ready")))
			_, _, err = conn.ReadMessage()
			require.NoError(t, err)

			create := func(title string) {
				utils.Must(utils.Must(app.db.Model("post")).Create(t.Context(), entity.New().Set("title", title).Set("content", "")))
			}
			next := func() (string, error) {
				_, message, err := conn.ReadMessage()
				var event struct {
					Data struct{ Title string }
				}
				if err == nil {
					require.NoError(t, json.Unmarshal(message, &event))
				}
				return event.Data.Title, err
			}

			create("before")
			title, err := next()
			require.NoError(t, err)
			assert.Equal(t, "before", title)

			tt.end(t, app, login, role)
			create("after")
			title, err = next()
			if tt.stays {
				require.NoError(t, err)
				assert.Equal(t, "after", title)
				return
			}
			assert.Empty(t, title)
			assert.True(t, fhws.IsCloseError(err, fhws.ClosePolicyViolation), "%v", err)
		})
	}
}
