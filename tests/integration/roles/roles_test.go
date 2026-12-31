package roles

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	toolservice "github.com/fastschema/fastschema/services/tool"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/golang-jwt/jwt/v4"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) { os.Exit(h.Run(m)) }

type createDatabase func(t *testing.T) db.Config

func TestSQLite(t *testing.T) {
	t.Parallel()
	runTests(t, true, func(t *testing.T) db.Config {
		return db.Config{Driver: "sqlite", Name: filepath.Join(t.TempDir(), "roles.db")}
	})
}

func TestMySQL(t *testing.T) { runOnServers(t, h.MysqlConfigs) }

func TestPostgres(t *testing.T) { runOnServers(t, h.PostgresConfigs) }

func runOnServers(t *testing.T, servers []h.DBConfig) {
	t.Parallel()
	h.OnServers(t, servers, func(t *testing.T, server h.DBConfig) {
		isNewest := slices.Contains(h.Newest(servers), server)
		runTests(t, isNewest, func(t *testing.T) db.Config { return h.AppDatabase(t, server) })
	})
}

// runTests runs the tests of what the database does: transactions, locks, foreign keys, times and
// the comparison of names. The rules for default roles and for values do not depend on its version.
func runTests(t *testing.T, withRules bool, create createDatabase) {
	run := func(name string, softDeletes bool, test func(t *testing.T, a *testApp)) {
		t.Run(name, func(t *testing.T) { test(t, newApp(t, create(t), softDeletes)) })
	}
	run("delete", false, testDelete)
	run("soft delete", true, testDelete)
	run("failed delete", false, testFailedDelete)
	run("deletes at the same time", false, testConcurrentDeletes)
	run("new permission at the same time", false, testNewPermission)
	run("names of roles", false, testRoleNames)
	if !withRules {
		return
	}
	run("default roles", false, testDefaultRoles)
	run("flags of default roles", false, testDefaultRoleFlags)
	run("root of default roles", false, testDefaultRoleRoot)
	run("give root to default roles", false, testGiveRoot)
	run("rename default roles", false, testRenameDefaultRoles)
	run("values of roles", false, testRoleValues)
	run("values of roles with soft delete", true, testRoleValues)
	run("failed update of the cache", false, testFailedCacheUpdate)
}

// testApp has the roles "reader", who may list users, and "librarian", who may list files
// and roles. The user and the API key have both.
type testApp struct {
	*fastschema.App

	t           *testing.T
	softDeletes bool
	send        func(method, path, token string, body any) (int, map[string]any)

	root, user, key   string // tokens
	reader, librarian *fs.Role
}

func newApp(t *testing.T, config db.Config, softDeletes bool) *testApp {
	t.Helper()
	config.UseSoftDeletes, config.LogQueries = softDeletes, false

	log := logger.CreateMockLogger(true)
	app, err := fastschema.New(&fs.Config{Dir: t.TempDir(), HideResourcesInfo: true, Logger: log, DBConfig: &config})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, app.Shutdown()) })
	require.NoError(t, toolservice.SetupRolesOnly(t.Context(), app.DB(), log))
	require.NoError(t, app.UpdateCache(t.Context()))

	handler := u.Must(app.HTTPAdaptor())
	a := &testApp{App: app, t: t, softDeletes: softDeletes}
	a.send = func(method, path, token string, body any) (int, map[string]any) {
		req := httptest.NewRequest(method, path, bytes.NewReader(u.Must(json.Marshal(body))))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp := httptest.NewRecorder()
		handler(resp, req)
		result := struct{ Data map[string]any }{}
		_ = json.Unmarshal(resp.Body.Bytes(), &result)
		return resp.Code, result.Data
	}

	a.root = a.newUser("admin", a.cached(fs.RoleAdmin.Name))
	a.reader = a.createRole("reader", "api.content.user.list")
	a.librarian = a.createRole("librarian", "api.content.file.list", "api.content.role.list")
	a.user = a.newUser("user", a.reader, a.librarian)
	status, created := a.send("POST", "/api/api-key", a.root, map[string]any{
		"name": "key", "role_ids": []any{a.reader.ID, a.librarian.ID},
	})
	require.Equal(t, 200, status)
	a.key, _ = created["key"].(string)

	return a
}

// newUser returns a token of a new user. A login needs the hash of a password, which would
// take more time than most of the tests.
func (a *testApp) newUser(name string, roles ...*fs.Role) string {
	a.t.Helper()
	user, err := db.Create[*fs.User](a.t.Context(), a.DB(), entity.New().Set("username", name).Set("provider", "local").
		Set("active", true).Set("roles", u.Map(roles, func(role *fs.Role) *entity.Entity { return entity.New(role.ID) })))
	require.NoError(a.t, err)
	user.RoleIDs = u.Map(roles, func(role *fs.Role) uuid.UUID { return role.ID })
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, &fs.UserJwtClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt: jwt.NewNumericDate(time.Now()), ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
		User: user,
	}).SignedString([]byte(a.Key()))
	require.NoError(a.t, err)
	return token
}

func (a *testApp) createRole(name string, resources ...string) *fs.Role {
	a.t.Helper()
	status, _ := a.send("POST", "/api/role", a.root, map[string]any{
		"name": name,
		"permissions": u.Map(resources, func(resource string) map[string]any {
			return map[string]any{"resource": resource, "value": "allow"}
		}),
	})
	require.Equal(a.t, 200, status)
	role := a.cached(name)
	require.NotNil(a.t, role)
	require.Len(a.t, role.Permissions, len(resources))
	return role
}

func (a *testApp) cached(name string) *fs.Role {
	for _, role := range a.Roles() {
		if role.Name == name {
			return role
		}
	}
	return nil
}

func (a *testApp) deleteRole(role *fs.Role) int {
	status, _ := a.send("DELETE", "/api/role/"+role.ID.String(), a.root, nil)
	return status
}

// stored counts the rows that belong to the role, without those that are only marked as
// deleted.
func (a *testApp) stored(role *fs.Role) (roles, permissions int) {
	a.t.Helper()
	roles, err := db.Builder[*fs.Role](a.DB()).Where(db.EQ("id", role.ID)).Count(context.Background())
	require.NoError(a.t, err)
	permissions, err = db.Builder[*fs.Permission](a.DB()).Where(db.EQ("role_id", role.ID)).Count(context.Background())
	require.NoError(a.t, err)
	return roles, permissions
}

func (a *testApp) rows(table string) int {
	a.t.Helper()
	rows, err := a.DB().Query(context.Background(), "SELECT * FROM "+table)
	require.NoError(a.t, err)
	return len(rows)
}

func (a *testApp) deleted(schemaName string) int {
	a.t.Helper()
	count, err := db.Builder[*fs.Activity](a.DB()).
		Where(db.EQ("schema_name", schemaName), db.EQ("action", fs.ActivityActionDelete)).
		Count(context.Background())
	require.NoError(a.t, err)
	return count
}

func (a *testApp) statuses(path string) []int {
	a.t.Helper()
	statuses := []int{}
	for _, token := range []string{a.user, a.key} {
		status, _ := a.send("GET", path, token, nil)
		statuses = append(statuses, status)
	}
	return statuses
}

func testDelete(t *testing.T, a *testApp) {
	type call struct {
		schema  string
		records int
		inTx    bool
	}
	calls := []call{}
	a.OnPostDBDelete(func(ctx context.Context, s *schema.Schema, _ *[]*db.Predicate, records []*entity.Entity, _ int) error {
		calls = append(calls, call{s.Name, len(records), db.TxFromContext(ctx) != nil})
		return nil
	})
	junction := u.Must(a.DB().SchemaBuilder().Schema("user")).Field("roles").Relation.JunctionTable
	roles, permissions, userRoles := a.rows("roles"), a.rows("permissions"), a.rows(junction)
	require.Equal(t, []int{200, 200}, a.statuses("/api/content/file"))
	require.Equal(t, []int{200, 200}, a.statuses("/api/content/user"))

	require.Equal(t, 200, a.deleteRole(a.librarian))
	storedRoles, storedPermissions := a.stored(a.librarian)
	assert.Zero(t, storedRoles)
	assert.Zero(t, storedPermissions)
	if a.softDeletes {
		assert.Equal(t, []int{roles, permissions}, []int{a.rows("roles"), a.rows("permissions")}, "marked only")
	} else {
		assert.Equal(t, []int{roles - 1, permissions - 2}, []int{a.rows("roles"), a.rows("permissions")})
		assert.Equal(t, userRoles-1, a.rows(junction))
	}

	assert.Equal(t, []call{{"permission", 2, true}, {"role", 1, true}}, calls)
	assert.Equal(t, 2, a.deleted("permission"))
	assert.Equal(t, 1, a.deleted("role"))

	// The user and the key lose only this role, at once.
	assert.Nil(t, a.cached("librarian"))
	assert.Equal(t, []int{403, 403}, a.statuses("/api/content/file"))
	assert.Equal(t, []int{200, 200}, a.statuses("/api/content/user"))
	storedRoles, storedPermissions = a.stored(a.reader)
	assert.Equal(t, []int{1, 1}, []int{storedRoles, storedPermissions})
	assert.Equal(t, 404, a.deleteRole(a.librarian))
}

// If a role is not deleted, it keeps its permissions.
func testFailedDelete(t *testing.T, a *testApp) {
	a.OnPostDBDelete(func(_ context.Context, s *schema.Schema, _ *[]*db.Predicate, _ []*entity.Entity, _ int) error {
		if s.Name == "role" {
			return errors.New("the role is needed")
		}
		return nil
	})
	require.Equal(t, 500, a.deleteRole(a.librarian))
	roles, permissions := a.stored(a.librarian)
	assert.Equal(t, []int{1, 2}, []int{roles, permissions})
	assert.Zero(t, a.deleted("permission"))
	assert.Zero(t, a.deleted("role"))
	assert.Equal(t, []int{200, 200}, a.statuses("/api/content/file"))
	require.NoError(t, a.UpdateCache(t.Context()))
	assert.Len(t, a.cached("librarian").Permissions, 2)
}

func testDefaultRoles(t *testing.T, a *testApp) {
	for _, name := range []string{fs.RoleAdmin.Name, fs.RoleUser.Name, fs.RoleGuest.Name} {
		role := a.cached(name)
		require.NotNil(t, role, name)
		_, err := db.Create[*fs.Permission](t.Context(), a.DB(), entity.New().
			Set("role_id", role.ID).Set("resource", "api.content.file.detail").Set("value", "allow"))
		require.NoError(t, err)
		_, before := a.stored(role)
		assert.Equal(t, 400, a.deleteRole(role), name)
		roles, permissions := a.stored(role)
		assert.Equal(t, 1, roles, name)
		assert.Equal(t, before, permissions, name)
	}
}

func testConcurrentDeletes(t *testing.T, a *testApp) {
	statuses := make([]int, 4)
	var requests sync.WaitGroup
	for i := range statuses {
		requests.Go(func() { statuses[i] = a.deleteRole(a.librarian) })
	}
	requests.Wait()
	for _, status := range statuses {
		assert.Contains(t, []int{200, 404}, status)
	}
	assert.Contains(t, statuses, 200)
	roles, permissions := a.stored(a.librarian)
	assert.Zero(t, roles+permissions)
	assert.Equal(t, []int{403, 403}, a.statuses("/api/content/file"))
}

// The delete does not see a permission that another request adds meanwhile, so the
// request has to wait.
func testNewPermission(t *testing.T, a *testApp) {
	for i := range 20 {
		role := a.createRole(fmt.Sprint("role", i), "api.content.file.list")
		var requests sync.WaitGroup
		requests.Go(func() { assert.Equal(t, 200, a.deleteRole(role)) })
		requests.Go(func() {
			// It fails if the role is gone already.
			_, _ = db.Create[*fs.Permission](t.Context(), a.DB(), entity.New().
				Set("role_id", role.ID).Set("resource", "api.content.file.detail").Set("value", "allow"))
		})
		requests.Wait()
		roles, permissions := a.stored(role)
		assert.Zero(t, roles+permissions)
	}
}

// An API key has the IDs of its roles, so it has the access of a role in the cache.
func testFailedCacheUpdate(t *testing.T, a *testApp) {
	setRule := func(rule string) {
		_, err := a.DB().Exec(t.Context(), "UPDATE roles SET rule = '"+rule+"' WHERE name = 'reader'")
		require.NoError(t, err)
	}
	setRule("not valid {{{")
	require.Equal(t, 500, a.deleteRole(a.librarian))
	roles, _ := a.stored(a.librarian)
	require.Zero(t, roles)
	assert.Equal(t, 500, a.deleteRole(a.librarian), "the cache is still old")

	setRule("")
	assert.Equal(t, 404, a.deleteRole(a.librarian))
	assert.Nil(t, a.cached("librarian"))
	assert.Equal(t, []int{403, 403}, a.statuses("/api/content/file"))
}
