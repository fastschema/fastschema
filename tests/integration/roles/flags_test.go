package roles

import (
	"net/url"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type flags struct{ Root, System bool }

// flagsOf returns the flags of all roles, by their names, as they are stored.
func (a *testApp) flagsOf() map[string]flags {
	a.t.Helper()
	all := map[string]flags{}
	for _, role := range u.Must(db.Builder[*fs.Role](a.DB()).Get(a.t.Context())) {
		all[role.Name] = flags{role.Root, role.System}
	}
	return all
}

// testDefaultRoleFlags checks that the APIs do not take the flags of a default role.
func testDefaultRoleFlags(t *testing.T, a *testApp) {
	ids := map[string]string{}
	for _, role := range u.Must(db.Builder[*fs.Role](a.DB()).Get(t.Context())) {
		ids[role.Name] = role.ID.String()
	}
	before := a.flagsOf()
	require.Equal(t, flags{true, true}, before["Admin"])
	require.Equal(t, flags{false, true}, before["User"])
	assertUnchanged := func(msg ...any) {
		t.Helper()
		require.Equal(t, before, a.flagsOf(), msg...)
		// The cache decides who is a root user.
		for _, role := range a.Roles() {
			assert.Equal(t, before[role.Name].Root, role.Root, msg...)
		}
		status, _ := a.send("GET", "/api/role", a.root, nil)
		require.Equal(t, 200, status, msg...)
		status, _ = a.send("GET", "/api/role", a.user, nil)
		require.Equal(t, 403, status, msg...)
	}
	bulk := func(filter string) string { return "/api/content/role/update?filter=" + url.QueryEscape(filter) }

	refused := func(flag string) []map[string]any {
		bodies := []map[string]any{
			{"$clear": map[string]any{flag: true}}, {"$clear": map[string]any{flag: nil}}, {"$add": map[string]any{flag: -1}},
			{"description": "x", "$set": map[string]any{flag: false}}, {flag: true, "$set": map[string]any{flag: false}},
			{flag: false, "$set": map[string]any{flag: true}},
		}
		for _, value := range []any{false, nil, 0, "false", "", "true"} {
			bodies = append(bodies, map[string]any{flag: value}, map[string]any{"$set": map[string]any{flag: value}})
		}
		return bodies
	}
	paths := map[string][]string{
		"root": {"/api/role/" + ids["Admin"], "/api/content/role/" + ids["Admin"], bulk(`{}`), bulk(`{"root":true}`), bulk(`{"name":{"$in":["Admin","reader"]}}`)},
		"system": {"/api/role/" + ids["Admin"], "/api/role/" + ids["Guest"], "/api/content/role/" + ids["User"], bulk(`{}`), bulk(`{"system":true}`),
			bulk(`{"name":{"$in":["Guest","reader"]}}`)},
	}
	for flag, targets := range paths {
		for _, path := range targets {
			for _, body := range refused(flag) {
				status, _ := a.send("PUT", path, a.root, body)
				assert.Equal(t, 400, status, "%s %v", path, body)
				assertUnchanged("%s %v", path, body)
			}
		}
	}

	// What the dashboard sends has all fields, and updates of other fields have no flags.
	whole := func(name string) map[string]any {
		return map[string]any{
			"name": name, "description": "New", "root": before[name].Root, "system": before[name].System, "rule": "",
			"permissions": []any{map[string]any{"resource": "api.content.file.list", "value": "allow"}},
		}
	}
	for _, name := range []string{"Admin", "User", "Guest", "reader"} {
		status, _ := a.send("PUT", "/api/role/"+ids[name], a.root, whole(name))
		require.Equal(t, 200, status, name)
		data := whole(name)
		delete(data, "permissions")
		for _, body := range []map[string]any{data, {"$set": data}, {"description": "Newer"}, {"$clear": map[string]any{"description": true}}} {
			status, _ = a.send("PUT", "/api/content/role/"+ids[name], a.root, body)
			require.Equal(t, 200, status, "%s %v", name, body)
		}
	}
	status, _ := a.send("PUT", "/api/role/"+ids["User"], a.root, map[string]any{"root": false})
	assert.Equal(t, 200, status, "the role does not have the flag")
	status, _ = a.send("PUT", bulk(`{"system":true}`), a.root, map[string]any{"system": true, "description": "All"})
	assert.Equal(t, 200, status)
	if a.DB().Dialect() != dialect.Postgres { // it has no numbers in bool columns
		for _, path := range []string{"/api/role/", "/api/content/role/"} {
			status, _ = a.send("PUT", path+ids["Admin"], a.root, map[string]any{"root": 1, "$set": map[string]any{"system": 1}})
			assert.Equal(t, 200, status, path)
		}
	}
	assertUnchanged("no real change")

	// Other roles can lose the flags, and Go code can change all.
	status, _ = a.send("PUT", "/api/role/"+ids["reader"], a.root, map[string]any{"root": true})
	require.Equal(t, 200, status)
	require.True(t, a.flagsOf()["reader"].Root)
	status, _ = a.send("PUT", "/api/content/role/"+ids["reader"], a.root, map[string]any{"root": false, "system": false})
	require.Equal(t, 200, status)
	assertUnchanged("another role")
	_, err := db.Update[*fs.Role](t.Context(), a.DB(), map[string]any{"system": false}, []*db.Predicate{db.EQ("name", "User")})
	require.NoError(t, err)
	assert.False(t, a.flagsOf()["User"].System)
}
