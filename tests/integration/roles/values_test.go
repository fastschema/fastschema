package roles

import (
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
