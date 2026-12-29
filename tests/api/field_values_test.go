package api_test

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTimesMustBeTimes(t *testing.T) {
	app := CreateTestApp(t)
	create := func(name string) string {
		resp, answer := app.Post("/api/content/role", map[string]any{"name": name}, app.adminToken)
		require.Equal(t, 200, resp.Code)
		role := struct{ ID string }{}
		app.ParseData(answer, &role)
		return role.ID
	}
	content := "/api/content/role/" + create("Editor")
	create("Author")
	refused := func(method, path string, body map[string]any) {
		t.Helper()
		send := app.Put
		if method == "POST" {
			send = app.Post
		}
		resp, answer := send(path, body, app.adminToken)
		assert.Equal(t, 400, resp.Code, "%s %v", path, body)
		if assert.NotNil(t, answer.Error, "%s %v", path, body) {
			assert.Equal(t, "VALIDATION_FAILED", answer.Error.Code, "%s %v", path, body)
		}
		resp, _ = app.Get("/api/content/role", app.adminToken)
		require.Equal(t, 200, resp.Code, "%s %v", path, body)
	}

	bulk := "/api/content/role/update?filter=" + url.QueryEscape(`{"system":false}`)
	for _, path := range []string{content, bulk, "/api/role/" + content[len("/api/content/role/"):]} {
		for _, amount := range []any{1, 0, "1"} {
			refused("PUT", path, map[string]any{"description": "x", "$add": map[string]any{"created_at": amount}})
			refused("PUT", path, map[string]any{"$add": map[string]any{"updated_at": amount, "id": amount}})
		}
		for _, value := range []any{5, "soon", true, "9999-12-31T23:59:59-05:00"} {
			refused("PUT", path, map[string]any{"description": "x", "created_at": value})
			refused("PUT", path, map[string]any{"$set": map[string]any{"created_at": value}})
		}
	}
	for _, path := range []string{"/api/content/role", "/api/role"} {
		refused("POST", path, map[string]any{"name": "Reader", "deleted_at": 5})
	}
}
