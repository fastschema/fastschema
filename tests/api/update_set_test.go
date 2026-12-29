package api_test

import (
	"net/url"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
)

func TestPasswordInSetBlock(t *testing.T) {
	app := CreateTestApp(t)
	login := func(password string) int {
		resp, _ := app.Post("/api/user/auth/local/login", map[string]any{"login": "user", "password": password})
		return resp.Code
	}
	set := func(password string) map[string]any {
		return map[string]any{"$set": map[string]any{"password": password, "first_name": "New"}}
	}
	record := "/api/content/user/" + app.normalUser.ID.String()

	resp, answer := app.Put(record, set("one record"), app.adminToken)
	app.AssertStatus(resp, 200)
	assert.Equal(t, 200, login("one record"))
	assert.Equal(t, 422, login("user123"))
	assert.NotContains(t, string(answer.Data), "password")
	assert.Contains(t, string(answer.Data), `"first_name":"New"`)

	filter := url.QueryEscape(`{"username":"user"}`)
	resp, _ = app.Put("/api/content/user/update?filter="+filter, set("many records"), app.adminToken)
	app.AssertStatus(resp, 200)
	assert.Equal(t, 200, login("many records"))

	// An empty password changes nothing, like an empty plain value.
	resp, _ = app.Put(record, set(""), app.adminToken)
	app.AssertStatus(resp, 200)
	assert.Equal(t, 200, login("many records"))

	utils.Must(db.Builder[*fs.User](app.db).Where(db.EQ("id", app.normalUser.ID)).
		Update(t.Context(), entity.New().Set("$set", entity.New().Set("password", "from code"))))
	assert.Equal(t, 200, login("from code"))
}
