package roles

import (
	"net/url"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roleValues struct {
	Name    string
	Deleted bool
}

// testRoleValues checks that PUT /api/role/:id stores no name and no time of deletion that
// breaks the app or the list of the roles.
func testRoleValues(t *testing.T, a *testApp) {
	stored := func() map[string]roleValues {
		t.Helper()
		all := map[string]roleValues{}
		for _, role := range u.Must(db.Builder[*fs.Role](a.DB()).Get(t.Context())) {
			all[role.ID.String()] = roleValues{role.Name, role.DeletedAt != nil}
		}
		status, _ := a.send("GET", "/api/content/role", a.root, nil)
		require.Equal(t, 200, status)
		return all
	}
	before := stored()
	require.Len(t, before, 5)
	set := func(name string, value any) []map[string]any {
		return []map[string]any{{name: value}, {"$set": map[string]any{name: value}}, {"description": "x", "$set": map[string]any{name: value}}}
	}

	const deleted = "2026-01-02T03:04:05Z"
	names, wrong := []map[string]any{}, []map[string]any{
		{"$add": map[string]any{"deleted_at": 1}}, {"$add": map[string]any{"deleted_at": deleted}},
	}
	for _, name := range []string{"", " ", "\t\n", "\u00a0"} {
		names = append(names, set("name", name)...)
	}
	for _, value := range []any{"", "soon", 1, 1.5, true, "2026-13-01T00:00:00Z", "9999-12-31T23:59:59-10:00", []any{deleted}, map[string]any{"a": 1}} {
		wrong = append(wrong, set("deleted_at", value)...)
	}
	system := append(append(set("deleted_at", deleted), wrong...),
		map[string]any{"$clear": map[string]any{"deleted_at": true}}, map[string]any{"deleted_at": deleted, "system": false})

	for id, role := range before {
		bodies := append([]map[string]any{}, names...)
		if role.Name == "reader" || role.Name == "librarian" {
			bodies = append(bodies, wrong...)
		} else {
			bodies = append(bodies, system...)
		}
		for _, body := range bodies {
			status, _ := a.send("PUT", "/api/role/"+id, a.root, body)
			assert.Equal(t, 400, status, "%s %v", role.Name, body)
			require.Equal(t, before, stored(), "%s %v", role.Name, body)
		}
		for _, body := range append(set("deleted_at", nil), map[string]any{"name": role.Name}) {
			status, _ := a.send("PUT", "/api/role/"+id, a.root, body)
			assert.Equal(t, 200, status, "%s %v", role.Name, body)
		}
	}
	require.Equal(t, before, stored())

	if !a.softDeletes {
		path := "/api/role/" + a.reader.ID.String()
		for _, body := range append(set("deleted_at", deleted), set("deleted_at", "2026-01-02 03:04:05")...) {
			status, _ := a.send("PUT", path, a.root, body)
			require.Equal(t, 200, status, "%v", body)
			require.True(t, stored()[a.reader.ID.String()].Deleted, "%v", body)
			status, _ = a.send("PUT", path, a.root, map[string]any{"$clear": map[string]any{"deleted_at": true}})
			require.Equal(t, 200, status)
			require.Equal(t, before, stored())
		}
	}
}

// testRoleNames checks that no role gets an empty name, and that a role that already has one
// can be loaded, renamed and deleted.
func testRoleNames(t *testing.T, a *testApp) {
	names := func() []string {
		t.Helper()
		roles := u.Must(db.Builder[*fs.Role](a.DB()).Get(t.Context()))
		return u.Map(roles, func(role *fs.Role) string { return role.Name })
	}
	before := names()
	one := func(role *fs.Role) string { return "/api/content/role/" + role.ID.String() }
	updates := []string{
		"/api/role/" + a.reader.ID.String(), one(a.reader), one(a.cached("Admin")),
		"/api/content/role/update?filter=" + url.QueryEscape(`{"name":"reader"}`),
	}
	for _, name := range []string{"", " ", "\t\n", "\u00a0"} {
		for _, path := range []string{"/api/role", "/api/content/role"} {
			status, _ := a.send("POST", path, a.root, map[string]any{"name": name, "description": "new"})
			assert.Equal(t, 400, status, "%s %q", path, name)
		}
		for _, body := range []map[string]any{{"name": name}, {"$set": map[string]any{"name": name}}} {
			for _, path := range updates {
				status, _ := a.send("PUT", path, a.root, body)
				assert.Equal(t, 400, status, "%s %v", path, body)
			}
		}
		require.ElementsMatch(t, before, names(), "%q", name)
	}

	for _, body := range []map[string]any{{}, {"name": nil}, {"name": 5}, {"name": true}} {
		status, _ := a.send("POST", "/api/role", a.root, body)
		assert.Equal(t, 400, status, "%v", body)
	}
	require.ElementsMatch(t, before, names())

	for _, name := range []string{"", " "} {
		clearName := func(role *fs.Role) {
			t.Helper()
			_, err := a.DB().Exec(t.Context(), "UPDATE roles SET name = '"+name+"' WHERE name = '"+role.Name+"'")
			require.NoError(t, err)
			require.NoError(t, a.UpdateCache(t.Context()))
			require.NotNil(t, a.cached(name))
			assert.Equal(t, []int{200, 200}, a.statuses("/api/content/user"), "the permissions of the role")
		}
		for _, path := range []string{"/api/role/" + a.reader.ID.String(), one(a.reader)} {
			clearName(a.reader)
			status, _ := a.send("GET", path, a.root, nil)
			assert.Equal(t, 200, status, path)
			status, _ = a.send("PUT", path, a.root, map[string]any{"description": "old"})
			assert.Equal(t, 200, status, path)
			status, _ = a.send("PUT", path, a.root, map[string]any{"name": "reader"})
			assert.Equal(t, 200, status, path)
			assert.NotNil(t, a.cached("reader"), path)
		}
		for _, path := range []string{"/api/role/", "/api/content/role/"} {
			role := a.createRole("old")
			clearName(role)
			status, _ := a.send("DELETE", path+role.ID.String(), a.root, nil)
			assert.Equal(t, 200, status, path)
			assert.Nil(t, a.cached(name), path)
		}
	}
	require.ElementsMatch(t, before, names())
}
