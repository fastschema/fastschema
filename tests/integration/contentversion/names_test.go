package contentversion

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func titledSchema(name, namespace string) string {
	return `{"name": "` + name + `", "namespace": "` + namespace + `", "label_field": "title", "versions": {}, "fields": [
		{"type": "string", "name": "title", "label": "Title"}]}`
}

func pageSchema(collation string) string {
	return `{"name": "page", "namespace": "pages", "label_field": "title", "primary_field": "slug", "versions": {}, "fields": [
		{"type": "string", "name": "slug", "label": "Slug", "unique": true` + collation + `},
		{"type": "string", "name": "title", "label": "Title"}]}`
}

// Tables that differ only in case are different ones, except on SQLite.
func TestTablesByCase(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		if d.config.Driver == "sqlite" {
			t.Skip("SQLite has no such tables")
		}
		a := d.start(t, appDir(t, map[string]string{"item": titledSchema("item", "items"), "other": titledSchema("other", "Items")}))
		x, y := a.create("item", map[string]any{"title": "x"}), a.create("other", map[string]any{"title": "y"})
		a.ok("PUT", "/api/content/item/"+x, map[string]any{"title": "z"})
		require.NoError(t, a.Services().Version().Cleanup(t.Context(), time.Now()))
		assert.Equal(t, "1 create, 2 update", a.versions("items", x))
		assert.Equal(t, "1 create", a.versions("Items", y))

		count, err := a.Services().Version().Purge(t.Context(), "other")
		require.NoError(t, err)
		assert.Equal(t, 1, count)
		assert.Equal(t, "1 create, 2 update", a.versions("items", x))
	})
}

// With a binary collation, two text keys can differ only in case.
func TestKeysByCase(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		collation := ""
		if d.config.Driver == "mysql" {
			collation = `, "db": {"collation": "utf8mb4_bin"}`
		}
		a := d.start(t, appDir(t, map[string]string{"page": pageSchema(collation)}))
		a.ok("POST", "/api/content/page", map[string]any{"slug": "abc", "title": "lower"})
		a.ok("PUT", "/api/content/page/abc", map[string]any{"title": "lower 2"})
		a.ok("POST", "/api/content/page", map[string]any{"slug": "ABC", "title": "upper"})
		assert.Equal(t, "1 create, 2 update", a.versions("pages", "abc"))
		assert.Equal(t, "lower", a.ok("GET", "/api/content/page/abc/versions/1", nil)["data"].(map[string]any)["title"])
		a.ok("DELETE", "/api/content/page/ABC", nil)
		assert.Equal(t, "1 create, 2 update", a.versions("pages", "abc"))
		require.NoError(t, a.Services().Version().Cleanup(t.Context(), time.Now()))
		assert.Equal(t, "1 create, 2 update", a.versions("pages", "abc"))
	})
}

// MySQL finds a text key in another case. The history and the check are the ones of the record.
func TestTextKeyInTheURL(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{"page": pageSchema("")}))
		a.ok("POST", "/api/content/page", map[string]any{"slug": "home", "title": "one"})
		a.ok("PUT", "/api/content/page/home?base_version=1", map[string]any{"title": "two"})
		path := "/api/content/page/HOME"
		if d.config.Driver != "mysql" {
			status, _ := a.send("GET", path, nil)
			assert.Equal(t, 404, status)
			path = "/api/content/page/home"
		}

		assert.Equal(t, "2", a.header("GET", path, nil, 200))
		assert.EqualValues(t, 2, a.ok("GET", path+"/versions", nil)["total"])
		for _, request := range [][2]string{
			{"PUT", "?base_version=1"}, {"DELETE", "?base_version=1"}, {"POST", "/versions/1/restore?base_version=1"},
		} {
			status, _ := a.send(request[0], path+request[1], map[string]any{"title": "three"})
			assert.Equal(t, 409, status, request)
		}
		assert.Equal(t, "3", a.header("PUT", path+"?base_version=2", map[string]any{"title": "three"}, 200))
		assert.Equal(t, []any{"title"}, a.ok("POST", path+"/versions/1/restore", nil)["restored"])
		assert.Equal(t, "one", a.ok("GET", path, nil)["title"])
		assert.Equal(t, "1 create, 2 update, 3 update, 4 restore", a.versions("pages", "home"))

		// The record goes without the app, and its key is used again.
		a.exec("DELETE FROM pages")
		a.ok("POST", "/api/content/page", map[string]any{"slug": "home", "title": "new"})
		assert.Equal(t, "1 create", a.versions("pages", "home"))
	})
}

const personSchema = `{"name": "person", "namespace": "people", "label_field": "title", "versions": {}, "fields": [
	{"type": "string", "name": "title", "label": "Title"},
	{"type": "string", "name": "phone", "label": "Phone", "optional": true,
		"getter": "$context.User() != nil && $context.User().IsRoot() ? $args.Value : $undefined"},
	{"type": "string", "name": "mobile", "label": "Mobile", "optional": true},
	{"type": "string", "name": "office", "label": "Office", "optional": true}
]}`

// another returns an empty database on the same server.
func (d *target) another(t *testing.T) *target {
	t.Helper()
	if d.config.Driver == "sqlite" {
		return &target{d.name, db.Config{Driver: "sqlite", Name: t.TempDir() + "/versions.db"}}
	}
	server := d.config
	server.Name = map[string]string{"mysql": "mysql", "pgx": "postgres"}[server.Driver]
	return &target{d.name, newDatabase(t, server, "")}
}

// withStores runs the test with the files and with the database as the store of the schemas.
func withStores(t *testing.T, d *target, test func(t *testing.T, d *target, store func(*fs.Config))) {
	t.Helper()
	for _, name := range []string{"files", "database"} {
		t.Run(name, func(t *testing.T) {
			own := d
			if name == "database" {
				own = d.another(t)
			}
			test(t, own, func(c *fs.Config) { c.SchemaConfig = &fs.SchemaConfig{Store: name} })
		})
	}
}

// fieldOf returns a field of the data of a schema.
func fieldOf(data map[string]any, name string) map[string]any {
	for _, field := range data["fields"].([]any) {
		if field := field.(map[string]any); field["name"] == name {
			return field
		}
	}
	return nil
}

// change sends a schema with other names of the fields, and with new fields.
func (i *instance) change(schemaName string, renames map[string]string, added []string, more ...func(data map[string]any)) (int, map[string]any) {
	i.t.Helper()
	data := i.ok("GET", "/api/schema/"+schemaName, nil)
	fields, items := []any{}, []any{}
	for _, item := range data["fields"].([]any) {
		field := item.(map[string]any)
		if to, ok := renames[field["name"].(string)]; ok {
			if to == "" {
				continue // removed
			}
			items = append(items, map[string]any{"from": field["name"], "to": to})
			field["name"] = to
		}
		fields = append(fields, field)
	}
	for _, name := range added {
		fields = append(fields, map[string]any{"type": "string", "name": name, "label": name, "optional": true})
	}
	data["fields"] = fields
	for _, change := range more {
		change(data)
	}
	return i.send("PUT", "/api/schema/"+schemaName, map[string]any{"schema": data, "rename_fields": items})
}

func (i *instance) changed(schemaName string, renames map[string]string, added ...string) {
	i.t.Helper()
	status, answer := i.change(schemaName, renames, added)
	require.Equal(i.t, 200, status, answer)
}

func (i *instance) versionData(path string, number int) map[string]any {
	i.t.Helper()
	return i.ok("GET", fmt.Sprintf("%s/versions/%d", path, number), nil)["data"].(map[string]any)
}

// Fields can get the names of each other in one change. The history follows the content.
func TestFieldNamesOfEachOther(t *testing.T) {
	tests := map[string]struct {
		renames map[string]string
		names   map[string]string // the names after the change by the ones before it
	}{
		"swap":  {map[string]string{"phone": "mobile", "mobile": "phone"}, map[string]string{"office": "office"}},
		"ring":  {map[string]string{"phone": "mobile", "mobile": "office", "office": "phone"}, nil},
		"chain": {map[string]string{"phone": "mobile", "mobile": "other"}, map[string]string{"office": "office"}},
	}
	onDatabases(t, func(t *testing.T, d *target) {
		for name, test := range tests {
			t.Run(name, func(t *testing.T) {
				withStores(t, d, func(t *testing.T, d *target, store func(*fs.Config)) {
					a := d.start(t, appDir(t, map[string]string{"person": personSchema}), store)
					content := map[string]any{"phone": "p", "mobile": "m", "office": "o"}
					id := a.create("person", map[string]any{"title": "t", "phone": "p", "mobile": "m", "office": "o"})
					path, expected := "/api/content/person/"+id, map[string]any{"title": "t"}
					maps.Copy(test.renames, test.names)
					for before, after := range test.renames {
						expected[after] = content[before]
					}

					a.changed("person", test.renames)
					record := a.ok("GET", path, nil)
					for field, value := range expected {
						assert.Equal(t, value, record[field], "the record, %s", field)
					}
					assert.Equal(t, expected, a.versionData(path, 1))
					assert.Empty(t, a.ok("GET", path+"/versions/1?compare=current", nil)["changed"])

					a.ok("PUT", path, map[string]any{"title": "u", "mobile": "new"})
					assert.Equal(t, "1 create, 2 update", a.versions("people", id), "no state is unknown")
					a.ok("POST", path+"/versions/1/restore", nil)
					assert.Equal(t, expected["mobile"], a.ok("GET", path, nil)["mobile"])
				})
			})
		}
	})
}

// A field keeps its history when it gets another name, and a new field with a former name does
// not get the history of another one.
func TestFieldNames(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		withStores(t, d, func(t *testing.T, d *target, store func(*fs.Config)) {
			a := d.start(t, appDir(t, map[string]string{"person": personSchema}), store)
			id := a.create("person", map[string]any{"title": "t", "phone": "p", "mobile": "m", "office": "o"})
			path := "/api/content/person/" + id

			// The field gets another name, and a new one gets its former name.
			a.changed("person", map[string]string{"office": "private_phone"}, "office")
			assert.Equal(t, map[string]any{"title": "t", "phone": "p", "mobile": "m", "private_phone": "o"}, a.versionData(path, 1))
			assert.Empty(t, a.ok("GET", path+"/versions/1?compare=current", nil)["changed"])
			a.ok("PUT", path, map[string]any{"title": "u", "private_phone": "o2", "phone": "p2", "office": "new"})
			assert.Equal(t, "1 create, 2 update", a.versions("people", id))
			restored := a.ok("POST", path+"/versions/1/restore", nil)
			assert.ElementsMatch(t, []any{"title", "phone", "private_phone"}, restored["restored"])
			assert.Equal(t, []any{map[string]any{"field": "office", "reason": "not_in_version"}}, restored["skipped"])
			assert.Equal(t, "new", a.ok("GET", path, nil)["office"])

			// A field that is removed and added again is a new one.
			a.changed("person", map[string]string{"mobile": ""})
			restored = a.ok("POST", path+"/versions/1/restore?dry_run=true", nil)
			assert.Contains(t, restored["skipped"], map[string]any{"field": "mobile", "reason": "field_removed"})
			a.changed("person", nil, "mobile")
			assert.NotContains(t, a.versionData(path, 1), "mobile")

			// What a client sends for the keys is not used.
			status, answer := a.change("person", nil, nil, func(data map[string]any) {
				data["versions"] = map[string]any{"keys": map[string]any{"mobile": "mobile"}}
			})
			require.Equal(t, 200, status, answer)
			assert.NotContains(t, a.versionData(path, 1), "mobile")
			assert.Equal(t, "o", a.versionData(path, 1)["private_phone"])
		})
	})
}

// A client that got no answer sends a change of a schema again.
func TestFieldNamesOfARepeatedRequest(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		withStores(t, d, func(t *testing.T, d *target, store func(*fs.Config)) {
			a := d.start(t, appDir(t, map[string]string{"person": personSchema}), store)
			id := a.create("person", map[string]any{"title": "t", "phone": "private"})
			path, schema := "/api/content/person/"+id, a.ok("GET", "/api/schema/person", nil)
			for _, field := range schema["fields"].([]any) {
				if field := field.(map[string]any); field["name"] == "phone" {
					field["name"] = "private_phone"
				}
			}
			schema["fields"] = append(schema["fields"].([]any), map[string]any{"type": "string", "name": "phone", "label": "Phone", "optional": true})
			request := map[string]any{"schema": schema, "rename_fields": []any{map[string]any{"from": "phone", "to": "private_phone"}}}

			a.ok("PUT", "/api/schema/person", request)
			keys := a.ok("GET", "/api/schema/person", nil)["versions"]
			a.ok("PUT", path, map[string]any{"phone": "public"})
			a.ok("PUT", "/api/schema/person", request)
			assert.Equal(t, keys, a.ok("GET", "/api/schema/person", nil)["versions"])
			assert.NotContains(t, a.versionData(path, 1), "phone")
			assert.Equal(t, "private", a.versionData(path, 1)["private_phone"])
			assert.Equal(t, "public", a.versionData(path, 2)["phone"])
			assert.Equal(t, "private", a.versionData(path, 2)["private_phone"])
			a.ok("PUT", path, map[string]any{"title": "u"})
			assert.Equal(t, "1 create, 2 update, 3 update", a.versions("people", id))
		})
	})
}

// A change of a schema that fails leaves the history as it was.
func TestFieldNamesAfterAFailedChange(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		withStores(t, d, func(t *testing.T, d *target, store func(*fs.Config)) {
			a := d.start(t, appDir(t, map[string]string{"person": personSchema}), store)
			id := a.create("person", map[string]any{"title": "same", "phone": "p", "mobile": "m"})
			a.create("person", map[string]any{"title": "same"})
			path, before := "/api/content/person/"+id, a.ok("GET", "/api/schema/person", nil)["versions"]

			status, _ := a.change("person", map[string]string{"phone": "mobile", "mobile": "phone"}, []string{"extra"}, func(data map[string]any) {
				data["db"] = map[string]any{"indexes": []any{map[string]any{"name": "one_title", "unique": true, "columns": []any{"title"}}}}
			})
			require.Equal(t, 500, status)
			assert.Equal(t, before, a.ok("GET", "/api/schema/person", nil)["versions"])
			assert.Equal(t, map[string]any{"title": "same", "phone": "p", "mobile": "m", "office": nil}, a.versionData(path, 1))
			a.ok("PUT", path, map[string]any{"phone": "p2"})
			assert.Equal(t, "1 create, 2 update", a.versions("people", id))
			assert.Equal(t, []any{"phone"}, a.ok("POST", path+"/versions/1/restore", nil)["restored"])
		})
	})
}

// Another process still has the old schema and saves in between.
func TestFieldNamesWithAnOldProcess(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		current, old := d.start(t, appDir(t, map[string]string{"person": personSchema})), d.start(t, appDir(t, map[string]string{"person": personSchema}))
		reader := current.role("reader", map[string]string{"api.content.person.detail": "allow", "api.content.person.versions": "allow"})
		id := current.create("person", map[string]any{"title": "t", "phone": "private"})
		path := "/api/content/person/" + id
		old.ok("PUT", path, map[string]any{"title": "before", "phone": "private 2"})
		current.changed("person", map[string]string{"phone": "private_phone"}, "phone")
		// PostgreSQL refuses the first statement of a connection that was prepared for the former
		// columns, also without versions.
		if status, _ := old.send("PUT", path, map[string]any{"title": "between"}); status != 200 {
			require.Equal(t, "pgx", d.config.Driver)
			old.ok("PUT", path, map[string]any{"title": "between"})
		}
		current.ok("PUT", path, map[string]any{"title": "after", "phone": "public"})

		last := int(current.ok("GET", path+"/versions?limit=1", nil)["items"].([]any)[0].(map[string]any)["number"].(float64))
		for number := range last {
			answer := current.raw("GET", fmt.Sprintf("%s/versions/%d", path, number+1), reader)
			require.Equal(t, 200, answer.Code)
			assert.NotContains(t, answer.Body.String(), `"private`, "version %d", number+1)
			assert.NotContains(t, answer.Body.String(), `"phone":"private`)
		}
		assert.Equal(t, "private 2", current.versionData(path, 2)["private_phone"])
		assert.Equal(t, "public", current.versionData(path, last)["phone"])
		assert.Equal(t, "private 2", current.versionData(path, last)["private_phone"])
	})
}

// A schema fits its versions again after an export and an import, and it can be used elsewhere.
func TestFieldNamesAfterAnImport(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{"person": personSchema}))
		id := a.create("person", map[string]any{"title": "t", "phone": "p"})
		path := "/api/content/person/" + id
		a.changed("person", map[string]string{"phone": "private_phone"}, "phone")
		exported, byHand := a.exportSchema("person"), a.ok("GET", "/api/schema/person", nil)
		a.ok("DELETE", "/api/schema/person", nil)
		a.importSchema(exported)
		assert.Equal(t, byHand["versions"], a.ok("GET", "/api/schema/person", nil)["versions"], "the schema has only the keys that are no names")
		assert.Equal(t, map[string]any{"title": "t", "private_phone": "p", "mobile": nil, "office": nil}, a.versionData(path, 1))

		// A schema that somebody has written knows nothing about the former fields.
		for _, add := range []func(){func() { a.importSchema(byHand) }, func() { a.ok("POST", "/api/schema", byHand) }} {
			a.ok("DELETE", "/api/schema/person", nil)
			byHand["versions"] = map[string]any{}
			add()
			assert.Empty(t, a.versionData(path, 1))
		}
		a.ok("PUT", path, map[string]any{"title": "u"})
		assert.Equal(t, "1 create, 2 baseline, 3 update", a.versions("people", id))

		exported["name"], exported["namespace"] = "contact", "contacts"
		a.importSchema(exported)
		id = a.create("contact", map[string]any{"title": "t", "phone": "a", "private_phone": "b"})
		a.ok("PUT", "/api/content/contact/"+id, map[string]any{"phone": "c", "private_phone": "d"})
		a.ok("POST", "/api/content/contact/"+id+"/versions/1/restore", nil)
		record := a.ok("GET", "/api/content/contact/"+id, nil)
		assert.Equal(t, "a", record["phone"])
		assert.Equal(t, "b", record["private_phone"])
	})
}

// The other side of a relation is a field too.
func TestFieldNamesOfRelations(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		tags := strings.Replace(tagSchema, `"label_field"`, `"versions": {}, "label_field"`, 1)
		a := d.start(t, appDir(t, map[string]string{"note": noteSchema, "tag": tags}))
		tag := a.create("tag", map[string]any{"name": "x"})
		id := a.create("note", map[string]any{"title": "a", "tags": []map[string]any{{"id": tag}}})
		a.ok("PUT", "/api/content/tag/"+tag, map[string]any{"name": "y"})
		a.changed("note", map[string]string{"tags": "labels"})
		assert.Equal(t, []any{tag}, a.versionData("/api/content/note/"+id, 1)["labels"])
		last := strings.Count(a.versions("tags", tag), ",") + 1
		assert.Equal(t, []any{id}, a.versionData("/api/content/tag/"+tag, last)["notes"])

		// The other side gets another name together with the relation.
		status, answer := a.change("note", map[string]string{"labels": "topics"}, nil, func(data map[string]any) {
			for _, field := range data["fields"].([]any) {
				if relation, ok := field.(map[string]any)["relation"].(map[string]any); ok {
					relation["field"] = "articles"
				}
			}
		})
		require.Equal(t, 200, status, answer)
		assert.Equal(t, []any{id}, a.versionData("/api/content/tag/"+tag, last)["articles"])
	})
}

// A relation to a single record keeps its content and its history, whichever side the change is for.
func TestHistoryOfARelationRenamedFromTheOtherSide(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{
			"doc":  withRelations("doc", singleRelation("label", "mark", "docs", false)),
			"mark": withRelations("mark", singleRelation("docs", "doc", "label", true)),
		}))
		mark := a.create("mark", map[string]any{"title": "x"})
		id := a.create("doc", map[string]any{"title": "a", "label": map[string]any{"id": mark}})
		path := "/api/content/doc/" + id
		status, answer := a.change("mark", map[string]string{"docs": "papers"}, nil, func(data map[string]any) {
			fieldOf(data, "papers")["relation"].(map[string]any)["field"] = "topic"
		})
		require.Equal(t, 200, status, answer)

		topic := func() any { return a.ok("GET", path+"?select=title,topic", nil)["topic"] }
		require.NotNil(t, topic())
		assert.Equal(t, mark, topic().(map[string]any)["id"])
		assert.Equal(t, mark, a.versionData(path, 1)["topic_id"])
		a.ok("PUT", path, map[string]any{"topic": map[string]any{"$clear": true}})
		require.Nil(t, topic())
		a.ok("POST", path+"/versions/1/restore", nil)
		require.NotNil(t, topic())
		assert.Equal(t, mark, topic().(map[string]any)["id"])
	})
}

func singleRelation(name, schema, other string, owner bool) string {
	return fmt.Sprintf(`{"type": "relation", "name": "%s", "label": "R", "optional": true,
		"relation": {"schema": "%s", "field": "%s", "type": "o2m", "owner": %t, "optional": true}}`, name, schema, other, owner)
}

func withRelations(name string, fields ...string) string {
	return strings.Replace(titledSchema(name, name+"s"), `"fields": [`, `"fields": [`+strings.Join(fields, ",")+",", 1)
}

// If a rename of a relation is sent again, or its field never existed, nothing tells what the
// client wants. The dashboard goes on from the answer of the last save, which has the names of
// the columns.
func TestRepeatedRenameOfARelation(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		withStores(t, d, func(t *testing.T, d *target, store func(*fs.Config)) {
			schemas, kinds := map[string]string{}, []string{"o2m", "o2o", "m2m"}
			for _, kind := range kinds {
				doc, mark, node := "doc"+kind, "mark"+kind, "node"+kind
				for name, content := range map[string]string{
					doc:  withRelations(doc, singleRelation("label", mark, "docs", false)),
					mark: withRelations(mark, singleRelation("docs", doc, "label", true)),
					node: withRelations(node, singleRelation("parent", node, "children", false), singleRelation("children", node, "parent", true)),
				} {
					schemas[name] = strings.ReplaceAll(content, `"o2m"`, `"`+kind+`"`)
				}
			}
			a := d.start(t, appDir(t, schemas), store)
			for _, kind := range kinds {
				for _, c := range []struct{ schema, target, from, to string }{
					{"doc" + kind, "mark" + kind, "label", "topic"}, {"node" + kind, "node" + kind, "parent", "whole"},
				} {
					link := any(map[string]any{"id": a.create(c.target, map[string]any{"title": "linked"})})
					if kind == "m2m" {
						link = []any{link}
					}
					record := "/api/content/" + c.schema + "/" + a.create(c.schema, map[string]any{"title": "a", c.from: link}) + "?select=title," + c.to
					path := "/api/schema/" + c.schema
					data := a.ok("PUT", path, map[string]any{"schema": a.ok("GET", path, nil)})
					fieldOf(data, c.from)["name"] = c.to
					request := map[string]any{"schema": data, "rename_fields": []any{map[string]any{"from": c.from, "to": c.to}}}
					a.ok("PUT", path, request)
					require.Contains(t, fmt.Sprint(a.ok("GET", record, nil)[c.to]), "linked", c.schema)
					refused := func(text string) {
						t.Helper()
						before := a.ok("GET", path, nil)
						status, answer := a.send("PUT", path, request)
						assert.Equal(t, 400, status, c.schema)
						assert.Contains(t, fmt.Sprint(answer), text)
						assert.Equal(t, before, a.ok("GET", path, nil))
						assert.Contains(t, fmt.Sprint(a.ok("GET", record, nil)[c.to]), "linked", c.schema)
					}
					refused("the relation " + c.from + " of the schema " + c.schema + " does not exist, perhaps it was renamed to " + c.to + " already: load the schema again")

					request["schema"], request["rename_fields"] = a.ok("GET", path, nil), []any{map[string]any{"from": "never", "to": c.to}}
					refused("the relation never of the schema " + c.schema + " does not exist")

					if kind == "o2m" {
						field := fieldOf(request["schema"].(map[string]any), c.to)
						field["name"], field["relation"].(map[string]any)["type"] = "last", "m2m"
						request["rename_fields"] = []any{map[string]any{"from": c.to, "to": "last"}}
						refused("cannot be renamed and become many-to-many at once")
					}
				}
			}
		})
	})
}

// Clients send back the columns of relations that they get from the API. These are not fields of
// their own, also if the relation gets another name.
func TestExcludeWithTheFieldsOfTheAPI(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		excluding := func(content, names string) string {
			return strings.Replace(content, `"versions": {}`, `"versions": {"exclude": [`+names+`]}`, 1)
		}
		node := withRelations("node", singleRelation("parent", "node", "children", false), singleRelation("children", "node", "parent", true))
		a := d.start(t, appDir(t, map[string]string{
			"node": excluding(node, `"children", "parent"`),
			"doc":  excluding(withRelations("doc", singleRelation("label", "mark", "docs", false)), `"label"`),
			"mark": withRelations("mark", singleRelation("docs", "doc", "label", true)),
		}))
		for _, change := range []struct {
			schema, from, to, other string
			exclude                 []any
		}{
			{"doc", "label", "topic", "docs", []any{"topic"}},
			{"node", "children", "parts", "whole", []any{"parts", "whole"}},
		} {
			data := a.ok("GET", "/api/schema/"+change.schema, nil)
			field := fieldOf(data, change.from)
			field["name"], field["relation"].(map[string]any)["field"] = change.to, change.other
			request := map[string]any{"schema": data, "rename_fields": []any{map[string]any{"from": change.from, "to": change.to}}}
			a.ok("PUT", "/api/schema/"+change.schema, request)
			exclude := a.ok("GET", "/api/schema/"+change.schema, nil)["versions"].(map[string]any)["exclude"]
			assert.ElementsMatch(t, change.exclude, exclude, change.schema)
		}
	})
}

// A new schema can add a relation to an existing one, with the name of one that was removed.
func TestFieldNamesOfANewSchema(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		tags := strings.Replace(tagSchema, `"label_field"`, `"versions": {}, "label_field"`, 1)
		a := d.start(t, appDir(t, map[string]string{"note": noteSchema, "tag": tags}))
		tag := a.create("tag", map[string]any{"name": "x"})
		id := a.create("note", map[string]any{"title": "a", "tags": []map[string]any{{"id": tag}}})
		a.ok("PUT", "/api/content/tag/"+tag, map[string]any{"name": "y"})
		path := "/api/content/tag/" + tag
		require.Equal(t, []any{id}, a.versionData(path, 2)["notes"])

		a.ok("DELETE", "/api/schema/note", nil)
		memo := strings.ReplaceAll(strings.ReplaceAll(noteSchema, `"note"`, `"memo"`), `"namespace": "notes"`, `"namespace": "memos"`)
		data := map[string]any{}
		require.NoError(t, json.Unmarshal([]byte(memo), &data))
		a.ok("POST", "/api/schema", data)
		assert.NotContains(t, a.versionData(path, 2), "notes")
	})
}

func TestRedactByName(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{"person": personSchema}))
		id := a.create("person", map[string]any{"title": "t", "phone": "secret-1", "mobile": "secret-2", "office": "o"})
		path, versions := "/api/content/person/"+id, a.Services().Version()
		a.changed("person", map[string]string{"phone": "private_phone"}, "phone")

		// The former name of a field that nothing has now is not another way to name it.
		a.changed("person", map[string]string{"office": "desk"})
		result, err := versions.Redact(t.Context(), "person", "office")
		require.NoError(t, err)
		assert.Zero(t, result.Changed)
		assert.Equal(t, "o", a.versionData(path, 1)["desk"])

		result, err = versions.Redact(t.Context(), "person", "private_phone")
		require.NoError(t, err)
		assert.Equal(t, 1, result.Changed)
		assert.NotContains(t, fmt.Sprint(a.versionData(path, 1)), "secret-1")

		// A name of today is never the one of a former field.
		a.ok("PUT", path, map[string]any{"title": "u"})
		a.changed("person", map[string]string{"mobile": ""})
		a.changed("person", nil, "mobile")
		result, err = versions.Redact(t.Context(), "person", "mobile")
		require.NoError(t, err)
		assert.Zero(t, result.Changed)
		require.Equal(t, []string{"key:mobile"}, result.Unknown)
		result, err = versions.Redact(t.Context(), "person", result.Unknown[0])
		require.NoError(t, err)
		// The version after the first command begins with the state before it, which has the field again.
		assert.Equal(t, 3, result.Changed)
		found, err := versions.Redact(t.Context(), "person", "nope")
		require.NoError(t, err)
		assert.Zero(t, found.Changed)
		assert.Empty(t, found.Unknown)
	})
}

// If versions were off for a while, nobody knows the former names of the fields. So the versions
// from before show nothing.
func TestVersionsTurnedOnAgain(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{"person": personSchema, "item": titledSchema("item", "items")}))
		reader := a.role("reader", map[string]string{"api.content.person.detail": "allow", "api.content.person.versions": "allow"})
		id := a.create("person", map[string]any{"title": "t", "phone": "private", "mobile": "m"})
		path := "/api/content/person/" + id
		a.changed("person", map[string]string{"phone": "private_phone"}, "phone")
		former := a.ok("GET", "/api/schema/person", nil)["versions"]
		set := func(schemaName string, versions any) {
			status, answer := a.change(schemaName, nil, nil, func(data map[string]any) { data["versions"] = versions })
			require.Equal(t, 200, status, answer)
		}
		for _, name := range []string{"person", "item"} {
			set(name, nil)
			set(name, former) // the keys of a client are not used
		}
		assert.True(t, a.logs("people", "purge person"))
		assert.False(t, a.logs("items", "purge"), "it has no old versions")
		assert.Equal(t, map[string]any{}, a.ok("GET", "/api/schema/item", nil)["versions"])

		answer := a.raw("GET", path+"/versions/1", reader)
		require.Equal(t, 200, answer.Code)
		assert.NotContains(t, answer.Body.String(), "private\"")
		assert.Empty(t, a.versionData(path, 1))
		assert.EqualValues(t, 1, a.ok("GET", path+"/versions", nil)["total"])
		assert.Empty(t, a.ok("GET", path+"/versions/1?compare=current", nil)["changed"])
		restored := a.ok("POST", path+"/versions/1/restore", nil)
		assert.Empty(t, restored["restored"])
		assert.Contains(t, restored["skipped"], map[string]any{"field": "title", "reason": "not_in_version"})
		status, _ := a.send("POST", path+"/versions/1/restore?fields=mobile", nil)
		assert.Equal(t, 200, status)
		record := a.ok("GET", path, nil)
		assert.Equal(t, []any{"t", "private", "m"}, []any{record["title"], record["private_phone"], record["mobile"]})

		a.ok("PUT", path+"?base_version=1", map[string]any{"title": "u"})
		assert.Equal(t, "1 create, 2 baseline, 3 update", a.versions("people", id))
		assert.Equal(t, "private", a.versionData(path, 2)["private_phone"])
		assert.Equal(t, []any{"title"}, a.ok("POST", path+"/versions/2/restore", nil)["restored"])

		// The table gets another name together with it, so its versions are still under the old one.
		set("person", nil)
		status, changed := a.change("person", nil, nil, setVersions(map[string]any{}), func(data map[string]any) { data["namespace"] = "members" })
		require.Equal(t, 200, status, changed)
		assert.Equal(t, "1 create, 2 baseline, 3 update, 4 restore", a.versions("members", id))
		for number := 1; number <= 4; number++ {
			assert.Empty(t, a.versionData(path, number))
		}
	})
}

// The renames of the table and of its fields fail together. Then the app is started again.
func TestHistoryAfterAFailureAndARestart(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		withStores(t, d, func(t *testing.T, d *target, store func(*fs.Config)) {
			dir := appDir(t, map[string]string{"person": personSchema})
			a := d.start(t, dir, store)
			id := a.create("person", map[string]any{"title": "same", "phone": "p", "mobile": "m", "office": "o"})
			a.create("person", map[string]any{"title": "same"})
			path := "/api/content/person/" + id
			change := func(unique bool) int {
				status, _ := a.change("person", map[string]string{"phone": "mobile", "mobile": "phone", "office": "desk"}, []string{"office"},
					func(data map[string]any) {
						data["namespace"] = "members"
						if unique {
							data["db"] = map[string]any{"indexes": []any{map[string]any{"name": "one_title", "unique": true, "columns": []any{"title"}}}}
						}
					})
				return status
			}
			restart := func() {
				require.NoError(t, a.Shutdown())
				a = d.start(t, dir, store)
			}
			check := func(table string, expected map[string]any) {
				t.Helper()
				assert.Equal(t, expected, a.versionData(path, 1))
				assert.Equal(t, "1 create", a.versions(table, id))
				assert.Empty(t, a.ok("GET", path+"/versions/1?compare=current", nil)["changed"])
			}

			before := map[string]any{"title": "same", "phone": "p", "mobile": "m", "office": "o"}
			require.Equal(t, 500, change(true))
			check("people", before)
			restart()
			check("people", before)
			after := map[string]any{"title": "same", "phone": "m", "mobile": "p", "desk": "o"}
			require.Equal(t, 200, change(false))
			check("members", after)
			restart()
			check("members", after)
		})
	})
}

// An excluded relation stays excluded with another name, also if exclude has its column, or if the
// name is changed from the other side.
func TestExcludedRelations(t *testing.T) {
	doc := func(exclude string) string {
		return `{"name": "doc", "namespace": "docs", "label_field": "title", "versions": {"exclude": ["` + exclude + `"]}, "fields": [
			{"type": "string", "name": "title", "label": "Title"},
			{"type": "uuid", "name": "label_id", "label": "Label", "optional": true},
			{"type": "relation", "name": "label", "label": "Label", "optional": true,
				"relation": {"schema": "label", "field": "docs", "type": "o2m", "optional": true}}]}`
	}
	const label = `{"name": "label", "namespace": "labels", "label_field": "name", "fields": [
		{"type": "string", "name": "name", "label": "Name"},
		{"type": "relation", "name": "docs", "label": "Docs", "optional": true,
			"relation": {"schema": "doc", "field": "label", "type": "o2m", "owner": true, "optional": true}}]}`
	onDatabases(t, func(t *testing.T, d *target) {
		withStores(t, d, func(t *testing.T, d *target, store func(*fs.Config)) {
			for _, exclude := range []string{"label", "label_id"} {
				for _, side := range []string{"doc", "label"} {
					a := d.another(t).start(t, appDir(t, map[string]string{"doc": doc(exclude), "label": label}), store)
					id := a.create("label", map[string]any{"name": "x"})
					path := "/api/content/doc/" + a.create("doc", map[string]any{"title": "a", "label": map[string]any{"id": id}})
					data, from, to := a.ok("GET", "/api/schema/"+side, nil), "label", "mark"
					if side == "label" {
						from, to = "docs", "papers"
						fieldOf(data, from)["relation"].(map[string]any)["field"] = "mark"
					}
					fieldOf(data, from)["name"] = to
					a.ok("PUT", "/api/schema/"+side, map[string]any{"schema": data, "rename_fields": []any{map[string]any{"from": from, "to": to}}})
					a.ok("PUT", path, map[string]any{"title": "b", "mark": map[string]any{"id": id}})
					last := int(a.ok("GET", path+"/versions", nil)["total"].(float64))
					for number := 1; number <= last; number++ {
						assert.NotContains(t, fmt.Sprint(a.versionData(path, number)), id, "%s, from the schema %s", exclude, side)
					}
					assert.Equal(t, map[string]any{"title": "b"}, a.versionData(path, last))
				}
			}
		})
	})
}
