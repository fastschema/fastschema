package roleservice_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFailedRoleChangesAreNotStored(t *testing.T) {
	testApp := createTestApp()
	send := func(method, path, body string) int {
		resp := utils.Must(testApp.server.Test(httptest.NewRequest(method, path, strings.NewReader(body)), -1))
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		return resp.StatusCode
	}
	count := func(predicate *db.Predicate) int {
		return utils.Must(db.Builder[*fs.Role](testApp.db).Where(predicate).Count(context.Background()))
	}

	// An invalid rule would keep the app from starting.
	assert.Equal(t, 400, send("POST", "/api/role", `{"name":"bad rule","rule":"this is not valid {{{"}`))
	assert.Equal(t, 0, count(db.EQ("name", "bad rule")))
	assert.NotEqual(t, 200, send("POST", "/api/role",
		`{"name":"bad permission","permissions":[{"resource":"a","value":"not valid {{{"}]}`))
	assert.Equal(t, 0, count(db.EQ("name", "bad permission")))

	require.Equal(t, 200, send("POST", "/api/role",
		`{"name":"good","rule":"$context.User().Active","permissions":[{"resource":"a","value":"allow"}]}`))
	good := utils.Must(db.Builder[*fs.Role](testApp.db).Where(db.EQ("name", "good")).Select("rule", "permissions").
		First(context.Background()))
	assert.Equal(t, "$context.User().Active", good.Rule)
	assert.Len(t, good.Permissions, 1)

	assert.NotEqual(t, 200, send("PUT", "/api/role/"+good.ID.String(), `{"$set":{"rule":"not valid {{{"}}`))
	assert.Equal(t, 1, count(db.EQ("rule", "$context.User().Active")))
}
