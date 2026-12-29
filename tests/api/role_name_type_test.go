package api_test

import (
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRoleNameMustBeText(t *testing.T) {
	app := CreateTestApp(t)
	resp, answer := app.Post("/api/role", map[string]any{"name": "Editor"}, app.adminToken)
	require.Equal(t, 200, resp.Code)
	editor := struct{ ID string }{}
	app.ParseData(answer, &editor)

	for name, id := range map[string]string{"Editor": editor.ID, fs.RoleUser.Name: app.userRoleID.String()} {
		for _, value := range []any{5, 1.5, true, []any{"a"}, map[string]any{"a": "b"}} {
			for _, body := range []map[string]any{
				{"name": value}, {"$set": map[string]any{"name": value}}, {"$add": map[string]any{"name": value}},
				{"name": name, "$set": map[string]any{"name": value}},
			} {
				resp, answer := app.Put("/api/role/"+id, body, app.adminToken)
				assert.Equal(t, 400, resp.Code, "%s %v", name, body)
				if assert.NotNil(t, answer.Error) {
					assert.Equal(t, "The name of a role must be a text", answer.Error.Message, "%s %v", name, body)
				}
			}
		}
		role := utils.Must(db.Builder[*fs.Role](app.db).Where(db.EQ("id", id)).First(t.Context()))
		assert.Equal(t, name, role.Name)
	}

	resp, _ = app.Put("/api/role/"+editor.ID, map[string]any{"name": "Author"}, app.adminToken)
	app.AssertStatus(resp, 200)
}
