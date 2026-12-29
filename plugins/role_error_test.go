package plugins_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The service for roles puts the error of a hook in front of the one of the rollback, so the
// places in the code are not at the end of the text.
func TestRoleServiceErrorOfHook(t *testing.T) {
	app, _ := newObjectsPlugin(t, false, `
const refuse = (c, schema, predicates, data) => { if (data.Get('description')) throw new Error('no change after 17:30:00\n    at noon 12:30:00 it is open'); };
const Config = config => config.OnPreDBUpdate(refuse);
export default { Config, refuse };`, func(string) {})
	role := utils.Must(db.Create[*fs.Role](t.Context(), app.DB(), entity.New().Set("name", "Editor")))
	server := newObjectsServer(t, app, func(c fs.Context) {
		c.Local("user", &fs.User{Active: true, Roles: []*fs.Role{{Name: "Admin", Root: true}}})
	})

	request := httptest.NewRequest(http.MethodPut, "/api/role/"+role.ID.String(), strings.NewReader(`{"description": "x"}`))
	response, err := server.Test(request, 20000)
	require.NoError(t, err)
	defer response.Body.Close()
	body := string(utils.Must(io.ReadAll(response.Body)))
	assert.Equal(t, http.StatusInternalServerError, response.StatusCode)
	assert.Contains(t, body, `no change after 17:30:00\n    at noon 12:30:00 it is open`)
	for _, place := range []string{"plugin.js", "(native)", "at refuse", "goroutine"} {
		assert.NotContains(t, body, place)
	}
}
