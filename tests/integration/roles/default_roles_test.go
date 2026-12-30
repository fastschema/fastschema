package roles

import (
	"net/url"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (a *testApp) put(path string, body map[string]any) int {
	a.t.Helper()
	status, _ := a.send("PUT", path, a.root, body)
	return status
}

func (a *testApp) roleID(name string) string {
	a.t.Helper()
	return u.Must(db.Builder[*fs.Role](a.DB()).Where(db.EQ("name", name)).First(a.t.Context())).ID.String()
}

// change updates a role with Go code, which has no limits.
func (a *testApp) change(name string, data map[string]any) {
	a.t.Helper()
	_, err := db.Update[*fs.Role](a.t.Context(), a.DB(), data, []*db.Predicate{db.EQ("name", name)})
	require.NoError(a.t, err)
}

// updatePaths returns the addresses that update one role.
func updatePaths(id string) []string {
	return []string{"/api/role/" + id, "/api/content/role/" + id, bulkPath(`{"id":"` + id + `"}`)}
}

func bulkPath(filter string) string {
	return "/api/content/role/update?filter=" + url.QueryEscape(filter)
}

// testGiveRoot checks that the APIs do not give the flag "root" to Guest and User, and that
// an app where one of them has it already works as before.
func testGiveRoot(t *testing.T, a *testApp) {
	before := a.flagsOf()
	assertRefused := func(path string, body map[string]any) {
		t.Helper()
		assert.Equal(t, 400, a.put(path, body), "%s %v", path, body)
		require.Equal(t, before, a.flagsOf(), "%s %v", path, body)
	}
	give := []map[string]any{
		{"root": true}, {"root": true, "description": "x"}, {"$set": map[string]any{"root": true}}, {"root": 1}, {"root": "true"},
		{"$add": map[string]any{"root": 1}}, {"root": false, "$set": map[string]any{"root": true}},
	}
	for _, name := range []string{"Guest", "User"} {
		for _, path := range append(updatePaths(a.roleID(name)), bulkPath(`{}`), bulkPath(`{"system":true}`)) {
			for _, body := range give {
				assertRefused(path, body)
			}
		}
	}

	// A change through another schema only connects the records.
	user := u.Must(db.Builder[*fs.User](a.DB()).Where(db.EQ("username", "user")).First(t.Context()))
	guest := map[string]any{"id": a.roleID("Guest"), "root": true, "name": "Visitor"}
	a.put("/api/content/user/"+user.ID.String(), map[string]any{"$add": map[string]any{"roles": []any{guest}}})
	require.Equal(t, before, a.flagsOf())
	a.send("POST", "/api/content/permission", a.root, map[string]any{"resource": "api.content.file.list", "value": "allow", "role": guest})
	require.Equal(t, before, a.flagsOf())

	for _, name := range []string{"Guest", "User"} {
		for _, path := range updatePaths(a.roleID(name)) {
			a.change(name, map[string]any{"root": true})
			require.True(t, a.cached(name).Root)
			for _, body := range []map[string]any{
				{"name": name, "description": "New", "root": true, "system": true, "rule": ""}, {"$set": map[string]any{"root": true}},
			} {
				require.Equal(t, 200, a.put(path, body), "%s %v", path, body)
				require.True(t, a.flagsOf()[name].Root)
			}
			require.Equal(t, 200, a.put(path, map[string]any{"root": false}), path)
			require.Equal(t, before, a.flagsOf())
			assertRefused(path, map[string]any{"root": true})
		}
	}

	// Other roles, and Admin if it lost the flag, can get it.
	require.Equal(t, 200, a.put("/api/role/"+a.roleID("reader"), map[string]any{"root": true}))
	a.change("reader", map[string]any{"root": false})
	a.change("User", map[string]any{"name": "Member"})
	member := updatePaths(a.roleID("Member"))
	before = a.flagsOf()
	for _, path := range member {
		assertRefused(path, map[string]any{"root": true})
	}

	a.change("Guest", map[string]any{"root": true})
	log := logger.CreateMockLogger(true)
	config := a.DB().Config().Clone()
	config.Hooks = nil
	app, err := fastschema.New(&fs.Config{Dir: t.TempDir(), HideResourcesInfo: true, Logger: log, DBConfig: config})
	require.NoError(t, err)
	defer func() { assert.NoError(t, app.Shutdown()) }()
	require.NoError(t, app.UpdateCache(t.Context()))
	warnings := 0
	for _, message := range log.Messages {
		if message.Type == "Warn" && strings.Contains(message.String(), "The role 'Guest' has the flag 'root'") {
			warnings++
		}
	}
	assert.Equal(t, 1, warnings)
}

// testRenameDefaultRoles checks that the APIs do not rename the default roles, and that a
// role that was renamed before can get its name back.
func testRenameDefaultRoles(t *testing.T, a *testApp) {
	names := func() map[string]string {
		t.Helper()
		all := map[string]string{}
		for _, role := range u.Must(db.Builder[*fs.Role](a.DB()).Get(t.Context())) {
			all[role.ID.String()] = role.Name
		}
		return all
	}
	before := names()
	assertRefused := func(path string, body map[string]any) {
		t.Helper()
		assert.Equal(t, 400, a.put(path, body), "%s %v", path, body)
		require.Equal(t, before, names(), "%s %v", path, body)
	}
	for _, name := range []string{"Admin", "User", "Guest"} {
		for _, path := range updatePaths(a.roleID(name)) {
			for _, newName := range []any{"Visitor", name + " ", "reader", "Admin2", nil, 5} {
				assertRefused(path, map[string]any{"name": newName})
				assertRefused(path, map[string]any{"name": name, "$set": map[string]any{"name": newName}})
			}
			assertRefused(path, map[string]any{"$clear": map[string]any{"name": true}})
			assertRefused(path, map[string]any{"$add": map[string]any{"name": "x"}})
			for _, body := range []map[string]any{{"name": name, "description": "New"}, {"$set": map[string]any{"name": name}}} {
				require.Equal(t, 200, a.put(path, body), "%s %v", path, body)
			}
		}
	}
	require.Equal(t, before, names())
	require.Equal(t, 200, a.put(updatePaths(a.roleID("reader"))[1], map[string]any{"name": "reader2"}))
	require.Equal(t, 200, a.put(updatePaths(a.roleID("reader2"))[0], map[string]any{"name": "reader"}))

	guest, admin := updatePaths(a.roleID("Guest")), updatePaths(a.roleID("Admin"))
	for i := range guest {
		a.change("Guest", map[string]any{"name": "Visitor"})
		before = names()
		for _, body := range []map[string]any{{"name": "Visitor", "description": "New"}, {"description": "Newer"}} {
			require.Equal(t, 200, a.put(guest[i], body), "%v", body)
		}
		for _, name := range []string{"Visitor2", "guest", "User", "Admin"} {
			assertRefused(guest[i], map[string]any{"name": name})
		}

		// The name belongs to another role, which is not a default role.
		other := a.createRole("Guest")
		before = names()
		assertRefused(guest[i], map[string]any{"name": "Guest"})
		require.Equal(t, 200, a.deleteRole(other))

		require.Equal(t, 200, a.put(guest[i], map[string]any{"name": "Guest"}), guest[i])
		require.NotNil(t, a.cached("Guest"))
		before = names()
		assertRefused(guest[i], map[string]any{"name": "Visitor"})

		// Everybody would be a root user with the old name.
		a.change("Guest", map[string]any{"name": "Visitor", "root": true})
		before = names()
		assertRefused(guest[i], map[string]any{"name": "Guest"})
		assertRefused(guest[i], map[string]any{"name": "Guest", "root": true})
		require.Equal(t, 200, a.put(guest[i], map[string]any{"name": "Guest", "root": false}), guest[i])
		require.Equal(t, flags{false, true}, a.flagsOf()["Guest"])

		a.change("Guest", map[string]any{"name": "Visitor"})
		a.change("Admin", map[string]any{"name": "Owner"})
		before = names()
		assertRefused(admin[i], map[string]any{"name": "Guest"})
		assertRefused(admin[i], map[string]any{"name": "Guest", "root": false})
		require.Equal(t, 200, a.put(admin[i], map[string]any{"name": "Admin"}), admin[i])
		require.Equal(t, 200, a.put(guest[i], map[string]any{"$set": map[string]any{"name": "Guest"}}), guest[i])
	}
}
