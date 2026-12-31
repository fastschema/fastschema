package schemaservice_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The requests of these tests have no user, so none of them is from a root user.
func TestSchemaAccess(t *testing.T) {
	coded := func(table, fields string) string {
		return `{"name":"coded","namespace":"` + table + `","label_field":"name","fields":[` + fields + `]}`
	}
	const (
		name       = `{"type":"string","name":"name","label":"Name"}`
		secret     = `{"type":"string","name":"secret","label":"Secret","optional":true,"getter":"$undefined"}`
		noGetter   = `{"type":"string","name":"secret","label":"Secret","optional":true}`
		otherCase  = `{"type":"string","name":"Secret","label":"Secret","optional":true}`
		withColumn = `{"type":"relation","name":"category","label":"C","optional":true,"relation":{"schema":"category","field":"codeds","type":"o2m","optional":true,"source_column":"secret"}}`
		hiddenID   = `{"type":"uuid","name":"hidden_id","label":"Hidden","optional":true,"getter":"$undefined"}`
		generated  = `{"type":"relation","name":"hidden","label":"H","optional":true,"relation":{"schema":"category","field":"codeds","type":"o2m","optional":true}}`
		renamed    = `{"type":"relation","name":"open","label":"H","optional":true,"relation":{"schema":"category","field":"linkeds","type":"o2m","optional":true}}`
		backs      = `{"type":"relation","name":"linkeds","label":"L","optional":true,"relation":{"schema":"linked","field":"hidden","type":"o2m","owner":true,"optional":true}}`
	)
	linked := `{"name":"linked","namespace":"linkeds","label_field":"name","fields":[` + name + "," + hiddenID + "," +
		strings.Replace(generated, "codeds", "linkeds", 1) + `]}`
	schemas := map[string]string{
		"coded": coded("codeds", name+","+hiddenID+","+secret), "tag": testTagJSON, "linked": linked,
		"category": strings.Replace(testCategoryJSON, `"fields": [`, `"fields": [`+backs+",", 1),
	}
	app, _, server := createSchemaService(t, &testSchemaSeviceConfig{extraSchemas: schemas})
	before := readDir(t, app.schemaDir)
	update := func(schema, more string) string { return `{"schema":` + schema + more + `}` }
	created := func(table, fields string) string {
		return `{"name":"new","namespace":"` + table + `","label_field":"name","fields":[` + fields + `]}`
	}

	for _, tt := range []struct{ name, method, path, body string }{
		{"new getter", "POST", "/schema", created("news", name+","+secret)},
		{"table of a schema", "POST", "/schema", created("categories", name)},
		{"table in another case", "POST", "/schema", created("Categories", name)},
		{"junction table", "POST", "/schema", created("roles_users", name)},
		{"table of the migrations", "POST", "/schema", created("fastschema_managed_objects", name)},
		{"change of the table", "PUT", "/schema/coded", update(coded("categories", name+","+hiddenID+","+secret), "")},
		{"rename of another table", "PUT", "/schema/coded",
			update(coded("codeds", name+","+hiddenID+","+secret), `,"rename_tables":[{"from":"categories","to":"codeds"}]`)},
		{"removed getter", "PUT", "/schema/coded", update(coded("codeds", name+","+hiddenID+","+noGetter), "")},
		{"removed field", "PUT", "/schema/coded", update(coded("codeds", name+","+hiddenID), "")},
		{"field in another case", "PUT", "/schema/coded", update(coded("codeds", name+","+hiddenID+","+secret+","+otherCase), "")},
		{"renamed field", "PUT", "/schema/coded",
			update(coded("codeds", name+","+hiddenID+","+secret), `,"rename_fields":[{"from":"secret","to":"open"}]`)},
		{"column of a relation", "PUT", "/schema/coded", update(coded("codeds", name+","+hiddenID+","+secret+","+withColumn), "")},
		{"rename to the field", "PUT", "/schema/coded",
			update(coded("codeds", name+","+hiddenID+","+secret), `,"rename_fields":[{"from":"name","to":"Secret"}]`)},
		{"generated column of a relation", "PUT", "/schema/coded", update(coded("codeds", name+","+hiddenID+","+secret+","+generated), "")},
		{"created with such a relation", "POST", "/schema", created("news", name+","+
			`{"type":"relation","name":"codeds","label":"C","optional":true,"relation":{"schema":"coded","field":"hidden","type":"o2m","owner":true,"optional":true}}`)},
		{"renamed relation", "PUT", "/schema/linked", update(strings.Replace(linked, strings.Replace(generated, "codeds", "linkeds", 1), renamed, 1),
			`,"rename_fields":[{"from":"hidden","to":"open"}]`)},
		{"deleted schema", "DELETE", "/schema/coded", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status, body := send(t, server, tt.method, tt.path, tt.body)
			assert.Equal(t, 403, status, body)
			assert.Equal(t, before, readDir(t, app.schemaDir))
		})
	}

	for _, tt := range []struct{ name, method, path, body string }{
		{"unchanged getter", "PUT", "/schema/coded", update(coded("codeds", name+","+hiddenID+","+secret), "")},
		{"unchanged relation", "PUT", "/schema/linked", update(linked, "")},
		{"free table", "POST", "/schema", created("news", name)},
		{"without getters", "DELETE", "/schema/new", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status, body := send(t, server, tt.method, tt.path, tt.body)
			assert.Equal(t, 200, status, body)
		})
	}
}

// A request for a schema also changes the other sides of its relations.
func TestFieldsOfRelatedSchemas(t *testing.T) {
	const (
		name   = `{"type":"string","name":"name","label":"Name"}`
		getter = `"getter":"$args.Value",`
	)
	field := func(name, more, relation string) string {
		return `{"type":"relation","name":"` + name + `","label":"R",` + more + `"optional":true,"relation":{` + relation + `,"optional":true}}`
	}
	schemaOf := func(name string, fields ...string) string {
		return `{"name":"` + name + `","namespace":"` + name + `s","label_field":"name","fields":[` + strings.Join(fields, ",") + `]}`
	}
	column := `{"type":"uuid","name":"shelf_id","label":"S",` + getter + `"optional":true}`
	tagsOf := func(name, other string) string {
		return field(name, "", `"schema":"book","field":"`+other+`","type":"m2m","owner":true`)
	}
	booksOf := func(name, other string) string {
		return field(name, "", `"schema":"book","field":"`+other+`","type":"o2m","owner":true`)
	}
	parent := field("parent", getter, `"schema":"node","field":"children","type":"o2m"`)
	children := func(name, other string) string {
		return field(name, "", `"schema":"node","field":"`+other+`","type":"o2m","owner":true`)
	}
	schemas := map[string]string{
		"book": schemaOf("book", name, column,
			field("tags", getter, `"schema":"tag","field":"books","type":"m2m"`),
			field("topics", "", `"schema":"tag","field":"works","type":"m2m"`),
			field("shelf", "", `"schema":"shelf","field":"books","type":"o2m"`),
			field("room", "", `"schema":"room","field":"books","type":"o2m"`)),
		"tag":   schemaOf("tag", name, tagsOf("books", "tags"), tagsOf("works", "topics")),
		"shelf": schemaOf("shelf", name, booksOf("books", "shelf")),
		"room":  schemaOf("room", name, booksOf("books", "room")),
		"node":  schemaOf("node", name, parent, children("children", "parent")),
	}
	app, _, server := createSchemaService(t, &testSchemaSeviceConfig{extraSchemas: schemas})
	before := readDir(t, app.schemaDir)
	update := func(schema, more string) string { return `{"schema":` + schema + more + `}` }
	const renamed = `,"rename_fields":[{"from":"books","to":"papers"}]`

	for _, tt := range []struct{ name, method, path, body string }{
		{"both sides renamed", "PUT", "/schema/tag", update(schemaOf("tag", name, tagsOf("papers", "labels"), tagsOf("works", "topics")), renamed)},
		{"own side renamed", "PUT", "/schema/tag", update(schemaOf("tag", name, tagsOf("papers", "tags"), tagsOf("works", "topics")), renamed)},
		{"removed", "PUT", "/schema/tag", update(schemaOf("tag", name, tagsOf("works", "topics")), "")},
		{"deleted schema", "DELETE", "/schema/tag", ""},
		{"column of the other side", "PUT", "/schema/shelf", update(schemaOf("shelf", name, booksOf("papers", "place")), renamed)},
		{"new relation with the name", "PUT", "/schema/shelf", update(schemaOf("shelf", name,
			field("papers", "", `"schema":"book","field":"shelf","type":"m2m","owner":true`)), "")},
		{"deleted schema with the column", "DELETE", "/schema/shelf", ""},
		{"same schema", "PUT", "/schema/node", update(schemaOf("node", name, parent), "")},
		{"relation without a getter", "PUT", "/schema/tag", update(schemaOf("tag", name, tagsOf("books", "tags"), tagsOf("papers", "subjects")),
			`,"rename_fields":[{"from":"works","to":"papers"}]`)},
		{"column without a getter", "PUT", "/schema/room", update(schemaOf("room", name, booksOf("papers", "place")), renamed)},
		{"deleted schema without a getter", "DELETE", "/schema/room", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status, body := send(t, server, tt.method, tt.path, tt.body)
			assert.Equal(t, 403, status, body)
			assert.Equal(t, before, readDir(t, app.schemaDir))
		})
	}

	for _, tt := range []struct{ name, method, path, body string }{
		{"new name of the schema", "PUT", "/schema/tag", update(schemaOf("label", name, tagsOf("books", "tags"), tagsOf("works", "topics")), "")},
		{"only the other side", "PUT", "/schema/label", update(schemaOf("label", name, tagsOf("books", "tags"), tagsOf("papers", "topics")),
			`,"rename_fields":[{"from":"works","to":"papers"}]`)},
		{"only the other side of a column", "PUT", "/schema/room", update(schemaOf("room", name, booksOf("papers", "room")), renamed)},
		{"new relation", "POST", "/schema", schemaOf("author", name, tagsOf("books", "authors"))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status, body := send(t, server, tt.method, tt.path, tt.body)
			assert.Equal(t, 200, status, body)
		})
	}
}

// A getter can use the other fields of the schema, so only root users change them.
func TestFieldsNextToAGetter(t *testing.T) {
	const (
		title = `{"type":"string","name":"title","label":"Title"}`
		phone = `{"type":"string","name":"phone","label":"Phone","optional":true,"getter":"$args.Entity.Get('closed') == true ? $undefined : $args.Value"}`
	)
	field := func(kind, name string) string {
		return `{"type":"` + kind + `","name":"` + name + `","label":"F","optional":true}`
	}
	relation := func(name, target, other, more string) string {
		return `{"type":"relation","name":"` + name + `","label":"R","optional":true,"relation":{"schema":"` + target + `","field":"` + other + `","optional":true,` + more + `}}`
	}
	schemaOf := func(name string, fields ...string) string {
		return `{"name":"` + name + `","namespace":"` + name + `s","label_field":"title","fields":[` + strings.Join(append([]string{title}, fields...), ",") + `]}`
	}
	closed, note := field("bool", "closed"), field("bool", "note")
	page, pages := relation("page", "page", "members", `"type":"o2m"`), relation("pages", "page", "groups", `"type":"m2m"`)
	card := relation("card", "page", "owner", `"type":"o2o"`)
	member := func(fields ...string) string { return schemaOf("member", append(fields, phone)...) }
	set := strings.Replace(phone, `"getter"`, `"setter"`, 1)
	app, _, server := createSchemaService(t, &testSchemaSeviceConfig{extraSchemas: map[string]string{
		"member": member(closed, note, page, pages, card), "other": schemaOf("other"),
		"page": schemaOf("page", relation("members", "member", "page", `"type":"o2m","owner":true`),
			relation("groups", "member", "pages", `"type":"m2m","owner":true`), relation("owner", "member", "card", `"type":"o2o","owner":true`)),
		"contact": schemaOf("contact", closed, note, set),
	}})
	before := readDir(t, app.schemaDir)
	send := func(path, schema string, renames ...string) (int, string) {
		items := []string{}
		for i := 0; i < len(renames); i += 2 {
			items = append(items, `{"from":"`+renames[i]+`","to":"`+renames[i+1]+`"}`)
		}
		return send(t, server, "PUT", "/schema/"+path, `{"schema":`+schema+`,"rename_fields":[`+strings.Join(items, ",")+`]}`)
	}

	for _, tt := range []struct {
		name, field, schema string
		renames             []string
	}{
		{"rename", "closed", member(field("bool", "was"), note, page, pages, card), []string{"closed", "was"}},
		{"remove", "closed", member(note, page, pages, card), nil},
		{"type", "closed", member(field("string", "closed"), note, page, pages, card), nil},
		{"name of another field", "closed", member(closed, page, pages, card), []string{"note", "closed"}},
		{"exchange", "closed", member(closed, note, page, pages, card), []string{"note", "closed", "closed", "note"}},
		{"rename of a relation", "page", member(closed, note, relation("leaf", "page", "members", `"type":"o2m"`), pages, card), []string{"page", "leaf"}},
		{"removed relation", "pages", member(closed, note, page, card), nil},
		{"type of a relation", "page", member(closed, note, relation("page", "page", "members", `"type":"o2o"`), pages, card), nil},
		{"owner", "card", member(closed, note, page, pages, relation("card", "page", "owner", `"type":"o2o","owner":true`)), nil},
		{"column", "page", member(closed, note, relation("page", "page", "members", `"type":"o2m","source_column":"leaf"`), pages, card), nil},
	} {
		status, body := send("member", tt.schema, tt.renames...)
		assert.Equal(t, 403, status, "%s: %s", tt.name, body)
		assert.Contains(t, body, "the field "+tt.field+" of the schema member", tt.name)
		assert.Contains(t, body, "because the field phone has a getter", tt.name)
		assert.Equal(t, before, readDir(t, app.schemaDir), tt.name)
	}

	leaf := relation("leaf", "other", "members", `"type":"o2m"`)
	for _, tt := range []struct {
		name, path, schema string
		renames            []string
	}{
		{"unchanged", "member", member(closed, note, page, pages, card), nil},
		{"new fields and labels", "member", strings.Replace(member(closed, note, page, pages, card, leaf, field("string", "more")), `"label":"F"`, `"label":"G"`, 1), nil},
		{"new name of the schema", "member", strings.ReplaceAll(member(closed, note, page, pages, card, leaf, field("string", "more")), `"name":"member","namespace":"members"`, `"name":"person","namespace":"people"`), nil},
		{"setter", "contact", schemaOf("contact", field("string", "was"), set), []string{"closed", "was"}},
	} {
		status, body := send(tt.path, tt.schema, tt.renames...)
		assert.Equal(t, 200, status, "%s: %s", tt.name, body)
	}
}

// A migration can change what is stored if some settings of a field change.
func TestSettingsNextToAGetter(t *testing.T) {
	const getter = `"getter":"$args.Entity.Get('closed') == false ? $args.Value : $undefined"`
	field := func(kind, name, more string) string {
		return `{"type":"` + kind + `","name":"` + name + `","label":"F"` + more + `}`
	}
	schemaOf := func(name, more string, fields ...string) string {
		return `{"name":"` + name + `","namespace":"` + name + `s","label_field":"title",` + more + `"fields":[` + strings.Join(append([]string{field("string", "title", "")}, fields...), ",") + `]}`
	}
	fields := []string{
		field("bool", "closed", `,"optional":true`), field("enum", "kind", `,"optional":true,"enums":[{"value":"a","label":"A"},{"value":"b","label":"B"}]`),
		field("int", "count", ""), field("string", "code", `,"size":20`), field("string", "long", `,"size":500`), field("text", "body", ""), field("bytes", "raw", ""),
		field("relation", "page", `,"optional":true,"relation":{"schema":"page","field":"members","type":"o2m","optional":true}`),
	}
	phone := field("string", "phone", `,"optional":true,`+getter)
	schemas := map[string]string{
		"member":  schemaOf("member", "", append(fields, phone)...),
		"contact": schemaOf("contact", "", append(fields[:7:7], field("string", "phone", `,"optional":true`))...),
		"page":    schemaOf("page", "", field("relation", "members", `,"optional":true,"relation":{"schema":"member","field":"page","type":"o2m","owner":true,"optional":true}`)),
		"log":     schemaOf("log", `"disable_timestamp":true,`, field("time", "created_at", `,"optional":true`), phone),
	}
	app, _, server := createSchemaService(t, &testSchemaSeviceConfig{extraSchemas: schemas})
	before := readDir(t, app.schemaDir)
	change := func(t *testing.T, name string, changes ...string) (int, string) {
		schema := schemas[name]
		for i := 0; i < len(changes); i += 2 {
			require.Equal(t, 1, strings.Count(schema, changes[i]), changes[i])
			schema = strings.Replace(schema, changes[i], changes[i+1], 1)
		}
		return send(t, server, "PUT", "/schema/"+name, `{"schema":`+schema+`}`)
	}

	for _, tt := range []struct {
		name, schema, field string
		changes             []string
	}{
		{"required", "member", "closed", []string{`"closed","label":"F","optional":true`, `"closed","label":"F"`}},
		{"required with a default", "member", "closed", []string{`"closed","label":"F","optional":true`, `"closed","label":"F","default":false`}},
		{"required relation", "member", "page", []string{`"page","label":"F","optional":true`, `"page","label":"F"`}},
		{"attribute", "member", "count", []string{`"name":"count"`, `"name":"count","db":{"attr":"UNSIGNED"}`}},
		{"collation", "member", "title", []string{`"name":"title"`, `"name":"title","db":{"collation":"utf8mb4_bin"}`}},
		{"increment", "member", "count", []string{`"name":"count"`, `"name":"count","db":{"increment":true}`}},
		{"key", "member", "count", []string{`"name":"count"`, `"name":"count","db":{"key":"UNI"}`}},
		{"removed enum value", "member", "kind", []string{`,{"value":"b","label":"B"}`, ``}},
		{"changed enum value", "member", "kind", []string{`"value":"b"`, `"value":"B"`}},
		{"smaller size", "member", "code", []string{`"size":20`, `"size":10`}},
		{"no size anymore", "member", "long", []string{`,"size":500`, ``}},
		{"first size of a string", "member", "title", []string{`"name":"title"`, `"name":"title","size":100`}},
		{"first size of a text", "member", "body", []string{`"name":"body"`, `"name":"body","size":1000`}},
		{"first size of bytes", "member", "raw", []string{`"name":"raw"`, `"name":"raw","size":100`}},
		{"field with the getter", "member", "phone", []string{`"name":"phone"`, `"name":"phone","size":10`}},
		{"generated timestamp", "log", "created_at", []string{`"disable_timestamp":true,`, ``}},
	} {
		status, body := change(t, tt.schema, tt.changes...)
		assert.Equal(t, 403, status, "%s: %s", tt.name, body)
		assert.Contains(t, body, "the field "+tt.field+" of the schema "+tt.schema, tt.name)
		assert.Contains(t, body, "settings that can change stored values", tt.name)
		assert.Equal(t, before, readDir(t, app.schemaDir), tt.name)
	}

	for _, tt := range []struct {
		name, schema string
		changes      []string
	}{
		{"unchanged", "member", nil},
		{"default", "member", []string{`"closed","label":"F"`, `"closed","label":"F","default":true`}},
		{"optional", "member", []string{`"title","label":"F"`, `"title","label":"F","optional":true`}},
		{"new enum value and label", "member", []string{`{"value":"b","label":"B"}`, `{"value":"c","label":"C"},{"value":"b","label":"D"}`}},
		{"larger size", "member", []string{`"size":20`, `"size":30`}},
		{"first size that is larger", "member", []string{`"name":"title"`, `"name":"title","size":300`}},
		{"empty db", "member", []string{`"name":"count"`, `"name":"count","db":{}`}},
		{"rule", "member", []string{`"name":"title"`, `"name":"title","validation":{"min_length":2}`}},
		{"other settings", "member", []string{`"name":"count"`, `"name":"count","unique":true,"sortable":true,"filterable":true,"immutable":true,"multiple":true`}},
		{"schema without a getter", "contact", []string{`"closed","label":"F","optional":true`, `"closed","label":"F","default":false`,
			`"size":20`, `"size":10`, `,{"value":"b","label":"B"}`, ``, `"name":"title"`, `"name":"title","db":{"collation":"utf8mb4_bin"}`}},
	} {
		status, body := change(t, tt.schema, tt.changes...)
		assert.Equal(t, 200, status, "%s: %s", tt.name, body)
		for name, content := range before {
			require.NoError(t, os.WriteFile(filepath.Join(app.schemaDir, name), []byte(content), 0600))
		}
		require.NoError(t, app.Reload(t.Context(), nil))
	}
}
