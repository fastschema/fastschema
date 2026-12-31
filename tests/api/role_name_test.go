package api_test

import (
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultRoleKeepsItsName(t *testing.T) {
	app := CreateTestApp(t)
	path := "/api/role/" + app.userRoleID.String()
	for _, body := range []map[string]any{
		{"name": "Other"},
		{"$set": map[string]any{"name": "Other"}},
		{"name": fs.RoleUser.Name, "$set": map[string]any{"name": "Other"}},
	} {
		resp, answer := app.Put(path, body, app.adminToken)
		require.Equal(t, 400, resp.Code, "%v", body)
		assert.Equal(t, "Can't rename default roles", answer.Error.Message)
	}

	resp, _ := app.Put(path, map[string]any{"$set": map[string]any{
		"name": fs.RoleUser.Name, "description": "New",
	}}, app.adminToken)
	app.AssertStatus(resp, 200)
}
