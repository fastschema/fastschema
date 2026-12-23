package contentservice_test

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
)

// Clients need to know what is wrong with a request, but not the statement and
// the tables of the database.
func TestContentServiceDatabaseErrors(t *testing.T) {
	service, server := createContentService(t)
	model := utils.Must(service.DB().Model("user"))
	ids := map[string]any{}
	for _, name := range []string{"first", "second"} {
		ids[name] = utils.Must(model.CreateFromJSON(t.Context(), `{"username": "`+name+`", "password": "test", "provider": "local"}`))
	}
	request := func(method, target, body string) (int, string) {
		resp := utils.Must(server.Test(httptest.NewRequest(method, target, strings.NewReader(body))))
		return resp.StatusCode, utils.Must(utils.ReadCloserToString(resp.Body))
	}

	duplicate := `{"username": "first", "password": "test", "provider": "local"}`
	filter := url.QueryEscape(`{"username": "second"}`)
	for target, body := range map[string]string{
		"POST /content/user": duplicate,
		fmt.Sprintf("PUT /content/user/%v", ids["second"]): `{"username": "first"}`,
		"PUT /content/user/update?filter=" + filter:        `{"username": "first"}`,
	} {
		method, path, _ := strings.Cut(target, " ")
		status, response := request(method, path, body)
		assert.Equal(t, 400, status, target)
		assert.Contains(t, response, "already exists", target)
		assert.NotContains(t, response, "constraint", target)
		assert.NotContains(t, response, "users.", target)
	}

	// Messages of the app stay.
	status, response := request("POST", "/content/blog", `{"unknown": 1}`)
	assert.Equal(t, 400, status)
	assert.Contains(t, response, "unknown not found")

	utils.Must(service.DB().Exec(t.Context(), "ALTER TABLE blogs RENAME TO moved"))
	for _, target := range []string{"GET /content/blog", "GET /content/blog/1", "DELETE /content/blog/1", "DELETE /content/blog/delete", "PUT /content/blog/1", "PUT /content/blog/update", "POST /content/blog"} {
		method, path, _ := strings.Cut(target, " ")
		status, response := request(method, path, `{"name": "blog"}`)
		assert.GreaterOrEqual(t, status, 400, target)
		assert.NotContains(t, response, "no such table", target)
		assert.NotContains(t, response, "sqlite", target)
	}
}
