package roleservice_test

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
)

func TestRoleServiceBrokenRules(t *testing.T) {
	app := createTestApp()
	description := utils.Must(app.db.SchemaBuilder().Schema("role")).Field("description")
	description.Validation = &schema.FieldValidation{Pattern: "^A", Message: "The description must be unique"}
	for target, body := range map[string]string{
		"POST /api/role": `{"name": "new", "description": "new"}`,
		fmt.Sprintf("PUT /api/role/%v", app.roleIDMap["User"]): `{"description": "new"}`,
	} {
		method, path, _ := strings.Cut(target, " ")
		resp := utils.Must(app.server.Test(httptest.NewRequest(method, path, strings.NewReader(body))))
		response := utils.Must(utils.ReadCloserToString(resp.Body))
		assert.Equal(t, 422, resp.StatusCode, target)
		assert.Contains(t, response, `"message":"The description must be unique"`, target)
		assert.Contains(t, response, `"field":"description"`, target)
	}
}
