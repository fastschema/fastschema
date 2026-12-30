package contentversion

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const memberSchema = `{"name": "member", "namespace": "members", "label_field": "title", "fields": [
	{"type": "string", "name": "title", "label": "Title"},
	{"type": "bool", "name": "closed", "label": "Closed", "optional": true},
	{"type": "string", "name": "phone", "label": "Phone", "optional": true,
		"getter": "$context.User().IsRoot() || $args.Entity.Get('closed') != true ? $args.Value : $undefined"},
	{"type": "string", "name": "note", "label": "Note", "optional": true}
]}`

// editor is a user who may do everything with schemas and content, but is not a root user.
func (i *instance) editor() *instance {
	i.t.Helper()
	editor := *i
	editor.token = i.role("editor", map[string]string{"api.schema.*": "allow", "api.content.*": "allow"})
	return &editor
}

func setVersions(value any) func(data map[string]any) {
	return func(data map[string]any) { data["versions"] = value }
}

// A getter gets the values that a version has. If a field is excluded, it gets the one of today.
func TestVersionsOfASchemaWithAGetter(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{"member": memberSchema, "item": titledSchema("item", "items")}))
		editor := a.editor()
		status, answer := editor.change("member", nil, nil, setVersions(map[string]any{"exclude": []string{"closed"}}))
		require.Equal(t, 403, status, answer)
		status, answer = editor.change("member", nil, nil, setVersions(map[string]any{}))
		require.Equal(t, 403, status, answer)

		status, answer = a.change("member", nil, nil, setVersions(map[string]any{"exclude": []string{"note"}}))
		require.Equal(t, 200, status, answer)
		path := "/api/content/member/" + a.create("member", map[string]any{"title": "t", "closed": true, "phone": "private"})
		a.ok("PUT", path, map[string]any{"closed": false, "phone": "public"})
		for _, exclude := range [][]string{{"closed"}, {"note", "closed"}} {
			status, answer = editor.change("member", nil, nil, setVersions(map[string]any{"exclude": exclude}))
			assert.Equal(t, 403, status, answer)
		}
		// The field takes the name of the excluded one.
		status, answer = editor.change("member", map[string]string{"note": "", "closed": "note"}, nil)
		assert.Equal(t, 403, status, answer)
		answerOf := func() string { return editor.raw("GET", path+"/versions/1", editor.token).Body.String() }
		assert.NotContains(t, answerOf(), "private")

		// Other changes are possible, and an excluded field can get another name.
		status, answer = editor.change("member", map[string]string{"note": "remark"}, []string{"more"}, func(data map[string]any) {
			data["versions"].(map[string]any)["keep"] = 7
		})
		require.Equal(t, 200, status, answer)
		assert.Equal(t, []any{"remark"}, editor.ok("GET", "/api/schema/member", nil)["versions"].(map[string]any)["exclude"])
		editor.changed("member", nil)
		status, answer = editor.change("member", nil, nil, setVersions(map[string]any{}))
		require.Equal(t, 200, status, answer)
		assert.NotContains(t, answerOf(), "private")
		status, answer = editor.change("member", nil, nil, setVersions(nil))
		require.Equal(t, 200, status, answer)
		status, _ = editor.change("item", nil, nil, setVersions(map[string]any{"exclude": []string{"title"}}))
		assert.Equal(t, 200, status, "it has no getter")
	})
}

// The keys decide which field gets the values of a version.
func TestVersionKeysOfOtherUsers(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{"person": personSchema}))
		editor := a.editor()
		path := "/api/content/person/" + a.create("person", map[string]any{"title": "t", "phone": "private", "mobile": "m"})
		status, answer := editor.change("person", nil, nil, setVersions(map[string]any{"keys": map[string]any{"mobile": "phone", "phone": "mobile"}}))
		require.Equal(t, 200, status, answer)
		assert.NotContains(t, editor.raw("GET", path+"/versions/1", editor.token).Body.String(), "private", "they are ignored")
		a.ok("DELETE", "/api/schema/person", nil)

		data := map[string]any{}
		require.NoError(t, json.Unmarshal([]byte(strings.ReplaceAll(titledSchema("person", "people"), `"Title"}`,
			`"Title"}, {"type": "string", "name": "mobile", "label": "Mobile", "optional": true}`)), &data))
		with := func(versions any) map[string]any {
			schema := maps.Clone(data)
			schema["versions"] = versions
			return schema
		}
		keys := with(map[string]any{"keys": map[string]any{"mobile": "phone"}})
		status, answer = editor.send("POST", "/api/schema", keys)
		assert.Equal(t, 403, status, answer)
		assert.Equal(t, 403, editor.sendImport(keys).Code)

		status, answer = editor.send("POST", "/api/schema", with(map[string]any{}))
		require.Equal(t, 200, status, answer)
		assert.Equal(t, map[string]any{}, editor.versionData(path, 1))
		a.ok("DELETE", "/api/schema/person", nil)
		editor.importSchema(with(map[string]any{}))
		assert.Equal(t, map[string]any{}, editor.versionData(path, 1))

		// Without versions of the table, there is nothing that they could show.
		schema := with(map[string]any{"keys": map[string]any{"mobile": "phone"}})
		schema["name"], schema["namespace"] = "contact", "contacts"
		editor.importSchema(schema)
		a.ok("DELETE", "/api/schema/person", nil)
		a.importSchema(keys)
		assert.Equal(t, map[string]any{"title": nil, "mobile": "private"}, withTitle(a.versionData(path, 1)), "a root user may do it")
	})
}

func withTitle(data map[string]any) map[string]any {
	data = maps.Clone(data)
	data["title"] = nil // The key of the title is not in this schema.
	return data
}
