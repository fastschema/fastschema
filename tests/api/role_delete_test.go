package api_test

import (
	"net/url"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultRolesCannotBeDeleted(t *testing.T) {
	app := CreateTestApp(t)
	count := func() int { return utils.Must(db.Builder[*fs.Role](app.db).Count(t.Context())) }
	create := func(name string) string {
		resp, answer := app.Post("/api/content/role", map[string]any{"name": name}, app.adminToken)
		require.Equal(t, 200, resp.Code)
		role := struct{ ID string }{}
		app.ParseData(answer, &role)
		return role.ID
	}
	bulk := func(filter string) string { return "/api/content/role/delete?filter=" + url.QueryEscape(filter) }
	editor := create("Editor")
	require.Equal(t, 4, count())

	paths := []string{bulk(`{}`), bulk(`{"system":true}`), bulk(`{"name":{"$in":["Editor","Admin"]}}`)}
	for _, id := range []uuid.UUID{app.adminRoleID, app.userRoleID, app.guestRoleID} {
		paths = append(paths, "/api/role/"+id.String(), "/api/content/role/"+id.String())
	}
	for _, path := range paths {
		resp, answer := app.Delete(path, app.adminToken)
		assert.Equal(t, 400, resp.Code, path)
		if assert.NotNil(t, answer.Error, path) {
			assert.Equal(t, "Can't delete default roles", answer.Error.Message, path)
		}
		assert.Equal(t, 4, count(), path)
	}

	resp, _ := app.Delete("/api/content/role/"+editor, app.adminToken)
	app.AssertStatus(resp, 200)
	create("Author")
	resp, _ = app.Delete(bulk(`{"name":"Author"}`), app.adminToken)
	app.AssertStatus(resp, 200)
	assert.Equal(t, 3, count())
}
