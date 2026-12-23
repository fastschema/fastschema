package roleservice_test

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
)

func TestRoleServiceDatabaseErrors(t *testing.T) {
	app := createTestApp()
	id := app.roleIDMap["User"]
	utils.Must(app.db.Exec(t.Context(), "ALTER TABLE permissions RENAME TO moved"))
	for _, target := range []string{"GET /api/role/%v", "POST /api/role", "PUT /api/role/%v"} {
		method, path, _ := strings.Cut(target, " ")
		if strings.Contains(path, "%v") {
			path = fmt.Sprintf(path, id)
		}
		body := `{"description": "new", "permissions": [{"resource": "a.b", "value": "allow"}]}`
		if method == "POST" {
			body = strings.Replace(body, "{", `{"name": "new", `, 1)
		}
		resp := utils.Must(app.server.Test(httptest.NewRequest(method, path, strings.NewReader(body))))
		response := utils.Must(utils.ReadCloserToString(resp.Body))
		assert.Equal(t, 500, resp.StatusCode, target)
		assert.NotContains(t, response, "no such table", target)
		assert.Contains(t, response, "Internal Server Error", target)
	}
}
