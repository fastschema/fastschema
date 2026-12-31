package contentversion

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/fs"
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

		// Other changes are possible. The getter can also use an excluded field.
		status, answer = editor.change("member", map[string]string{"note": "remark"}, nil)
		require.Equal(t, 403, status, answer)
		a.changed("member", map[string]string{"note": "remark"})
		status, answer = editor.change("member", nil, []string{"more"}, func(data map[string]any) {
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
		// A client can send any flag of a schema.
		status, answer = editor.change("member", nil, nil, func(data map[string]any) { data["is_junction_schema"] = true })
		require.Equal(t, 200, status, answer)
		status, answer = editor.change("member", nil, nil, func(data map[string]any) {
			delete(data, "is_junction_schema")
			data["versions"] = map[string]any{"exclude": []string{"closed"}}
		})
		assert.Equal(t, 403, status, answer)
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

func without(names ...string) func(data map[string]any) {
	return func(data map[string]any) {
		fields := []any{}
		for _, field := range data["fields"].([]any) {
			if !strings.Contains(" "+strings.Join(names, " ")+" ", fmt.Sprintf(" %s ", field.(map[string]any)["name"])) {
				fields = append(fields, field)
			}
		}
		data["fields"] = fields
	}
}

func withField(name, kind string) func(data map[string]any) {
	return func(data map[string]any) {
		data["fields"] = append(data["fields"].([]any), map[string]any{"type": kind, "name": name, "label": name, "optional": true})
	}
}

// If a schema has a getter, only root users change its fields, also those that versions exclude.
func TestStoredFieldsOfASchemaWithAGetter(t *testing.T) {
	type renames [][2]string
	type request struct {
		name    string
		renames renames
		changes []func(data map[string]any)
	}
	as := func(from, to string) func(data map[string]any) {
		return func(data map[string]any) { fieldOf(data, from)["name"] = to }
	}
	swap := func(data map[string]any) {
		x, y := fieldOf(data, "closed"), fieldOf(data, "other")
		x["name"], y["name"] = "other", "closed"
	}
	type changes = []func(data map[string]any)
	refused := []request{
		{"rename", renames{{"closed", "was"}}, changes{as("closed", "was")}},
		{"rename and new field", renames{{"closed", "was"}}, changes{as("closed", "was"), withField("closed", "bool")}},
		{"remove", nil, changes{without("closed")}},
		{"type", nil, changes{func(data map[string]any) { fieldOf(data, "closed")["type"] = "string" }}},
		{"exchange", renames{{"closed", "other"}, {"other", "closed"}}, changes{swap}},
		{"excluded field takes the name", renames{{"note", "closed"}}, changes{without("note"), setVersions(map[string]any{})}},
		{"excluded field replaces it", renames{{"note", "closed"}}, changes{without("closed"), as("note", "closed")}},
		{"two renames to one name", renames{{"closed", "note"}, {"note", "note"}}, changes{without("closed")}},
		{"two renames to its name", renames{{"note", "closed"}, {"closed", "closed"}}, changes{without("note"), setVersions(map[string]any{})}},
		{"over a name in between", renames{{"note", "x"}, {"x", "closed"}}, changes{without("note"), setVersions(map[string]any{})}},
		{"case", renames{{"closed", "Closed"}}, changes{as("closed", "Closed")}},
		{"case without a rename", nil, changes{as("closed", "Closed")}},
		{"former name in another case", renames{{"CLOSED", "was"}}, changes{withField("was", "bool")}},
		{"exclude", nil, changes{setVersions(map[string]any{"exclude": []string{"closed", "note"}})}},
		{"rename of an excluded field", renames{{"note", "remark"}}, changes{as("note", "remark")}},
		{"with its new name", renames{{"note", "remark"}}, changes{as("note", "remark"), setVersions(map[string]any{"exclude": []string{"remark"}})}},
		{"rename of an excluded field and new field", renames{{"note", "remark"}}, changes{as("note", "remark"), withField("note", "bool")}},
		{"rename and not excluded anymore", renames{{"note", "remark"}}, changes{as("note", "remark"), setVersions(map[string]any{})}},
		{"removed excluded field", nil, changes{without("note"), setVersions(map[string]any{})}},
		{"rename and turned off", renames{{"closed", "was"}}, changes{as("closed", "was"), setVersions(nil)}},
	}
	allowed := []request{
		{"new field and label", nil, changes{withField("more", "string"), func(data map[string]any) { fieldOf(data, "closed")["label"] = "New" }}},
		{"keep", nil, changes{setVersions(map[string]any{"keep": 7, "exclude": []string{"note"}})}},
		{"not excluded anymore", nil, changes{setVersions(map[string]any{})}},
		{"name of the schema", nil, changes{func(data map[string]any) { data["name"], data["namespace"] = "person", "people" }}},
		{"turned off", nil, changes{setVersions(nil)}},
	}
	member := strings.Replace(strings.Replace(memberSchema, `"fields": [`, `"versions": {"exclude": ["note"]}, "fields": [
		{"type": "bool", "name": "other", "label": "Other", "optional": true},`, 1),
		`"string", "name": "note"`, `"bool", "name": "note"`, 1)
	onDatabases(t, func(t *testing.T, d *target) {
		withStores(t, d, func(t *testing.T, d *target, store func(*fs.Config)) {
			schemas := map[string]string{"member": member}
			for i := range allowed {
				name := fmt.Sprintf("member%d", i)
				schemas[name] = strings.Replace(strings.Replace(member, `"member"`, `"`+name+`"`, 1), `"members"`, `"`+name+`s"`, 1)
			}
			a := d.start(t, appDir(t, schemas), store)
			editor := a.editor()
			path := "/api/content/member/" + a.create("member", map[string]any{"title": "t", "closed": true, "phone": "private"})
			a.ok("PUT", path, map[string]any{"closed": false, "phone": "public"})
			send := func(name string, r request) (int, map[string]any) {
				data, items := a.ok("GET", "/api/schema/"+name, nil), []any{}
				for _, change := range r.changes {
					change(data)
				}
				for _, item := range r.renames {
					items = append(items, map[string]any{"from": item[0], "to": item[1]})
				}
				request := map[string]any{"schema": data, "rename_fields": items}
				status, answer := editor.send("PUT", "/api/schema/"+name, request)
				if status == 200 && data["name"] == name {
					again, text := editor.send("PUT", "/api/schema/"+name, request)
					assert.Equal(t, status, again, "%s, sent again: %v", r.name, text)
				}
				return status, answer
			}

			before := a.ok("GET", "/api/schema/member", nil)
			for _, r := range refused {
				status, answer := send("member", r)
				assert.Equal(t, 403, status, "%s: %v", r.name, answer)
				assert.Equal(t, before, a.ok("GET", "/api/schema/member", nil), r.name)
			}
			shown := editor.raw("GET", path+"/versions/1", editor.token)
			assert.Equal(t, 200, shown.Code)
			assert.NotContains(t, shown.Body.String(), "private")
			for i, r := range allowed {
				status, answer := send(fmt.Sprintf("member%d", i), r)
				assert.Equal(t, 200, status, "%s: %v", r.name, answer)
			}
			a.changed("member", map[string]string{"closed": "was"}) // by a root user
		})
	})
}

// The fields can also be changed from the schema at the other side of a relation.
func TestStoredRelationsOfASchemaWithAGetter(t *testing.T) {
	doc := `{"name": "doc", "namespace": "docs", "label_field": "title", "versions": {}, "fields": [
		{"type": "string", "name": "title", "label": "Title"},
		{"type": "string", "name": "phone", "label": "Phone", "optional": true, "getter": "$context.User().IsRoot() ? $args.Value : $undefined"},
		{"type": "relation", "name": "label", "label": "Label", "optional": true,
			"relation": {"schema": "label", "field": "docs", "type": "o2m", "optional": true}},
		{"type": "relation", "name": "groups", "label": "Groups", "optional": true,
			"relation": {"schema": "group", "field": "docs", "type": "m2m", "owner": true, "optional": true}}]}`
	related := func(name, field, kind string) string {
		return `{"name": "` + name + `", "namespace": "` + name + `s", "label_field": "name", "fields": [
			{"type": "string", "name": "name", "label": "Name"},
			{"type": "relation", "name": "docs", "label": "Docs", "optional": true,
				"relation": {"schema": "doc", "field": "` + field + `", "type": "` + kind + `", "owner": ` + fmt.Sprint(kind == "o2m") + `, "optional": true}}]}`
	}
	relation := func(name, field string) func(data map[string]any) {
		return func(data map[string]any) { fieldOf(data, name)["relation"].(map[string]any)["field"] = field }
	}
	onDatabases(t, func(t *testing.T, d *target) {
		withStores(t, d, func(t *testing.T, d *target, store func(*fs.Config)) {
			a := d.start(t, appDir(t, map[string]string{
				"doc": doc, "label": related("label", "label", "o2m"), "group": related("group", "groups", "m2m"),
			}), store)
			editor := a.editor()
			label, group := a.create("label", map[string]any{"name": "l"}), a.create("group", map[string]any{"name": "g"})
			path := "/api/content/doc/" + a.create("doc", map[string]any{
				"title": "t", "label": map[string]any{"id": label}, "groups": []any{map[string]any{"id": group}},
			})
			stored := a.versionData(path, 1)
			for _, name := range []string{"label", "group"} {
				own := map[string]string{"label": "label", "group": "groups"}[name]
				for _, r := range []struct {
					name    string
					renames map[string]string
					more    []func(data map[string]any)
				}{
					{"rename of the other side", map[string]string{"docs": "papers"}, []func(map[string]any){relation("papers", "mark")}},
					{"remove", map[string]string{"docs": ""}, nil},
					{"a new relation with its name", map[string]string{"docs": ""}, []func(map[string]any){func(data map[string]any) {
						data["fields"] = append(data["fields"].([]any), map[string]any{"type": "relation", "name": "others", "label": "O", "optional": true,
							"relation": map[string]any{"schema": "doc", "field": own, "type": "m2m", "owner": name == "label", "optional": true}})
					}}},
				} {
					status, answer := editor.change(name, r.renames, nil, r.more...)
					assert.Equal(t, 403, status, "%s, %s: %v", name, r.name, answer)
				}
				status, answer := editor.send("DELETE", "/api/schema/"+name, nil)
				assert.Equal(t, 403, status, "%s: %v", name, answer)
			}
			assert.Equal(t, stored, a.versionData(path, 1))

			// The relations stay the same.
			status, answer := editor.change("group", map[string]string{"docs": "papers"}, []string{"more"})
			assert.Equal(t, 200, status, answer)
			status, answer = editor.change("label", nil, nil, func(data map[string]any) { data["name"], data["namespace"] = "mark", "marks" })
			assert.Equal(t, 200, status, answer)
			assert.Equal(t, stored, a.versionData(path, 1))
			assert.Empty(t, a.ok("GET", path+"/versions/1?compare=current", nil)["changed"])
			status, answer = a.change("mark", map[string]string{"docs": ""}, nil)
			assert.Equal(t, 200, status, "a root user may do it: %v", answer)
		})
	})
}

// Such changes of settings can fill the empty values of the records.
func TestSettingsOfASchemaWithAGetter(t *testing.T) {
	member := `{"name": "member", "namespace": "members", "label_field": "title", "fields": [
		{"type": "string", "name": "title", "label": "Title"},
		{"type": "bool", "name": "closed", "label": "Closed", "optional": true},
		{"type": "int", "name": "level", "label": "Level", "optional": true},
		{"type": "enum", "name": "kind", "label": "Kind", "optional": true, "enums": [{"value": "open", "label": "O"}, {"value": "other", "label": "P"}]},
		{"type": "string", "name": "phone", "label": "Phone", "optional": true,
			"getter": "$context.User().IsRoot() || $args.Entity.Get('closed') == false ? $args.Value : $undefined"}]}`
	onDatabases(t, func(t *testing.T, d *target) {
		withStores(t, d, func(t *testing.T, d *target, store func(*fs.Config)) {
			a := d.start(t, appDir(t, map[string]string{"member": member}), store)
			editor, path := a.editor(), "/api/content/member/"+a.create("member", map[string]any{"title": "t", "phone": "p"})
			schema, record, shown := a.ok("GET", "/api/schema/member", nil), a.ok("GET", path, nil), editor.ok("GET", path, nil)
			for name, value := range map[string]any{"closed": false, "level": 0, "kind": "open"} {
				status, answer := editor.change("member", nil, nil, func(data map[string]any) {
					field := fieldOf(data, name)
					field["optional"], field["default"] = false, value
					if name == "kind" {
						field["enums"] = field["enums"].([]any)[:1]
					}
				})
				assert.Equal(t, 403, status, "%s: %v", name, answer)
				assert.Equal(t, schema, a.ok("GET", "/api/schema/member", nil), name)
				assert.Equal(t, record, a.ok("GET", path, nil), name)
				assert.Equal(t, shown, editor.ok("GET", path, nil), name)
			}
			status, answer := editor.change("member", nil, nil, func(data map[string]any) { fieldOf(data, "closed")["default"] = false })
			assert.Equal(t, 200, status, answer)
			assert.Equal(t, record, a.ok("GET", path, nil), "only new records get a default")
		})
	})
}

type badge struct {
	Title string `json:"title"`
	Code  string `json:"code" fs:"optional" fs.getter:"$context.User().IsRoot() ? $args.Value : $undefined"`
}

// The getters of FastSchema itself do not use relations that an app adds. Nobody knows that of the
// ones in the system schemas of an app.
func TestRelationsToSystemSchemas(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, nil), func(c *fs.Config) { c.SystemSchemas = []any{badge{}} })
		editor, doc := a.editor(), map[string]any{}
		content := withRelations("doc", singleRelation("author", "user", "docs", false), singleRelation("badge", "badge", "docs", false))
		require.NoError(t, json.Unmarshal([]byte(content), &doc))
		editor.ok("POST", "/api/schema", doc)
		status, answer := editor.change("doc", map[string]string{"badge": ""}, nil)
		assert.Equal(t, 403, status, answer)
		assert.Contains(t, fmt.Sprint(answer), "the field docs of the schema badge")
		status, answer = editor.change("doc", map[string]string{"author": "writer"}, nil)
		assert.Equal(t, 200, status, answer)
		status, answer = editor.change("doc", map[string]string{"writer": ""}, nil)
		assert.Equal(t, 200, status, answer)
	})
}
