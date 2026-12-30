package roleservice_test

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOnlyRootWritesRules(t *testing.T) {
	app := createTestApp()
	app.user = &fs.User{Roles: []*fs.Role{fs.RoleUser}}
	send := func(method, path, body string) (int, string) {
		req := httptest.NewRequest(method, "/api/role"+path, strings.NewReader(body))
		resp, err := app.server.Test(req, -1)
		require.NoError(t, err)
		defer resp.Body.Close()
		return resp.StatusCode, utils.Must(utils.ReadCloserToString(resp.Body))
	}

	id := utils.Must(app.roleModel.Create(t.Context(), entity.New().Set("name", "ruled").Set("rule", "true")))
	utils.Must(utils.Must(app.db.Model("permission")).Create(t.Context(), entity.New().
		Set("resource", "a").Set("value", "1 == 1").Set("role_id", id)))
	path := "/" + fmt.Sprint(id)

	for _, tt := range []struct {
		method, body string
		status       int
	}{
		{"POST", `{"name":"new","rule":"true"}`, 403},
		{"POST", `{"name":"new","permissions":[{"resource":"a","value":"true"}]}`, 403},
		{"POST", `{"name":"new","permissions":[{"resource":"a","value":"allow"}]}`, 200},
		{"PUT", `{"rule":"false"}`, 403},
		{"PUT", `{"root":true}`, 403},
		{"PUT", `{"$set":{"root":1}}`, 403},
		{"PUT", `{"$add":{"root":1}}`, 403},
		{"PUT", `{"rule":null}`, 403},
		{"PUT", `{"$set":{"rule":"false"}}`, 403},
		{"PUT", `{"$clear":{"rule":true}}`, 403},
		{"PUT", `{"$add":{"permissions":[{"id":"` + fmt.Sprint(id) + `"}]}}`, 403},
		{"PUT", `{"permissions":[{"resource":"a","value":"allow"}]}`, 403},
		{"PUT", `{"rule":"true","permissions":[{"resource":"a","value":"1 == 1"}]}`, 200},
	} {
		requestPath := path
		if tt.method == "POST" {
			requestPath = ""
		}
		status, body := send(tt.method, requestPath, tt.body)
		assert.Equal(t, tt.status, status, "%s %s: %s", tt.method, tt.body, body)
	}

	app.user = &fs.User{Roles: []*fs.Role{fs.RoleAdmin}}
	status, body := send("PUT", path, `{"rule":"false"}`)
	assert.Equal(t, 200, status, body)
}
