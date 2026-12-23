package api_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A permission for one schema must not give access to the records of related ones.
func TestRelationAccess(t *testing.T) {
	setup := func(t *testing.T, resources ...string) (*TestApp, string) {
		app := CreateTestApp(t)
		app.config.AuthConfig.TokenCheckCache = -1
		permissions := []*fs.Permission{}
		for _, resource := range resources {
			permissions = append(permissions, &fs.Permission{Resource: resource, Value: "allow"})
		}
		app.authService.Roles = func() []*fs.Role {
			return []*fs.Role{
				{ID: app.adminRoleID, Name: fs.RoleAdmin.Name, Root: true},
				{ID: app.userRoleID, Name: fs.RoleUser.Name, Permissions: permissions},
				{ID: app.guestRoleID, Name: fs.RoleGuest.Name, Permissions: permissions},
			}
		}
		file, err := db.Create[*fs.File](t.Context(), app.db, fs.Map{
			"disk": "d", "name": "n", "path": "p", "type": "t", "size": 1, "owner_id": app.adminUser.ID,
		})
		require.NoError(t, err)
		return app, file.ID.String()
	}
	query := func(params ...string) string {
		values := url.Values{}
		for i := 0; i < len(params); i += 2 {
			values.Set(params[i], params[i+1])
		}
		return "?" + values.Encode()
	}
	requests := map[string]string{
		"select a field":       query("select", "name,owner.email"),
		"select a relation":    query("select", "owner"),
		"select further":       query("select", "owner.roles.users.email"),
		"options":              query("select", "name", "select_options", `{"owner":{"limit":1}}`),
		"filter":               query("filter", `{"owner.email":{"$like":"a%"}}`),
		"filter in a group":    query("filter", `{"$or":[{"name":"x"},{"$and":[{"owner.email":"a"},{"name":"n"}]}]}`),
		"filter in an options": query("select", "users", "select_options", `{"users":{"filter":{"roles.name":"Admin"}}}`),
	}

	for name, params := range requests {
		t.Run(name, func(t *testing.T) {
			app, id := setup(t, "api.content.file.*")
			for _, token := range []string{app.normalToken, ""} {
				resp, _ := app.Get("/api/content/file"+params, token)
				assert.Equal(t, 403, resp.Code)
			}
			if name != "filter" && name != "filter in a group" {
				resp, _ := app.Get("/api/content/file/"+id+params, app.normalToken)
				assert.Equal(t, 403, resp.Code)
			}
			resp, _ := app.Get("/api/content/file"+params, app.adminToken)
			assert.Equal(t, 200, resp.Code, "root users can read everything")
		})
	}

	t.Run("allowed", func(t *testing.T) {
		for _, permission := range []string{"api.content.user.list", "api.content.user.detail"} {
			app, id := setup(t, "api.content.file.*", permission)
			for _, path := range []string{"", "/" + id} {
				resp, _ := app.Get("/api/content/file"+path+query("select", "name,owner.email"), app.normalToken)
				assert.Equal(t, 200, resp.Code)
				resp, _ = app.Get("/api/content/file"+path+query("select", "owner.roles.name"), app.normalToken)
				assert.Equal(t, 403, resp.Code, "each schema on the way needs a permission")
			}
		}
	})

	t.Run("without relations", func(t *testing.T) {
		app, _ := setup(t, "api.content.file.*")
		resp, _ := app.Get("/api/content/file"+query("select", "name,owner_id", "filter", `{"name":"n"}`), app.normalToken)
		assert.Equal(t, 200, resp.Code)
	})

	t.Run("roles of the user list", func(t *testing.T) {
		for _, allowed := range []bool{false, true} {
			permissions := []string{"api.content.user.list"}
			if allowed {
				permissions = append(permissions, "api.content.role.list")
			}
			app, _ := setup(t, permissions...)
			resp, data := app.Get("/api/content/user", app.normalToken)
			require.Equal(t, 200, resp.Code)
			assert.Equal(t, allowed, strings.Contains(string(data.Data), `"roles"`))
		}
	})

	t.Run("bulk changes do not reveal matches", func(t *testing.T) {
		app, _ := setup(t, "api.content.file.*")
		filter := query("filter", `{"owner.email":{"$like":"a%"}}`)
		resp, _ := app.Put("/api/content/file/update"+filter, map[string]any{"name": "changed"}, app.normalToken)
		assert.Equal(t, 403, resp.Code)
		resp, _ = app.Delete("/api/content/file/delete"+filter, app.normalToken)
		assert.Equal(t, 403, resp.Code)
	})
}

// Password hashes are never returned, so filters and orders must not tell anything
// about them either.
func TestPasswordsCannotBeCompared(t *testing.T) {
	app := CreateTestApp(t)
	filter := url.QueryEscape(`{"$or":[{"username":"x"},{"password":{"$like":"$%"}}]}`)
	for name, request := range map[string]string{
		"filter":            "/api/content/user?filter=" + filter,
		"related filter":    "/api/content/role?filter=" + url.QueryEscape(`{"users.password":{"$like":"$%"}}`),
		"filter in options": "/api/content/role?select=users&select_options=" + url.QueryEscape(`{"users":{"filter":{"password":{"$like":"$%"}}}}`),
		"order":             "/api/content/user?sort=password",
		"order in options":  "/api/content/role?select=users&select_options=" + url.QueryEscape(`{"users":{"sort":"-password"}}`),
	} {
		t.Run(name, func(t *testing.T) {
			resp, body := app.Get(request, app.adminToken)
			assert.Equal(t, 400, resp.Code, body)
		})
	}

	resp, _ := app.Put("/api/content/user/update?filter="+filter, map[string]any{"active": true}, app.adminToken)
	assert.Equal(t, 400, resp.Code)
	resp, _ = app.Delete("/api/content/user/delete?filter="+filter, app.adminToken)
	assert.Equal(t, 400, resp.Code)
}
