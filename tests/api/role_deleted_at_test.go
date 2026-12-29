package api_test

import (
	"net/url"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultRolesCannotGetADeletionTime(t *testing.T) {
	app := CreateTestApp(t, func(config *db.Config) { config.UseSoftDeletes = true })
	count := func() int { return utils.Must(db.Builder[*fs.Role](app.db).Count(t.Context())) }
	resp, answer := app.Post("/api/content/role", map[string]any{"name": "Editor"}, app.adminToken)
	require.Equal(t, 200, resp.Code)
	editor := struct{ ID string }{}
	app.ParseData(answer, &editor)
	require.Equal(t, 4, count())

	const deleted = "2026-01-02T03:04:05Z"
	bulk := func(filter string) string { return "/api/content/role/update?filter=" + url.QueryEscape(filter) }
	for _, path := range []string{
		"/api/content/role/" + app.userRoleID.String(), "/api/content/role/" + app.adminRoleID.String(),
		bulk(`{}`), bulk(`{"system":true}`), bulk(`{"name":{"$in":["Editor","Guest"]}}`),
	} {
		for _, body := range []map[string]any{
			{"deleted_at": deleted}, {"$set": map[string]any{"deleted_at": deleted}}, {"description": "x", "$set": map[string]any{"deleted_at": deleted}},
			{"system": false, "deleted_at": deleted},
		} {
			resp, answer := app.Put(path, body, app.adminToken)
			assert.Equal(t, 400, resp.Code, "%s %v", path, body)
			if assert.NotNil(t, answer.Error, "%s %v", path, body) {
				assert.Equal(t, "Can't delete default roles", answer.Error.Message)
			}
			require.Equal(t, 4, count(), "%s %v", path, body)
		}
		resp, _ := app.Put(path, map[string]any{"deleted_at": nil, "description": "New"}, app.adminToken)
		assert.Equal(t, 200, resp.Code, path)
	}

	resp, _ = app.Put("/api/content/role/"+editor.ID, map[string]any{"deleted_at": deleted}, app.adminToken)
	assert.Equal(t, 200, resp.Code)
	assert.Equal(t, 3, count())
}
