package schemaservice_test

import (
	"bytes"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func send(t *testing.T, server *restfulresolver.Server, method, url, body string) (int, string) {
	t.Helper()
	resp, err := server.Test(httptest.NewRequest(method, url, strings.NewReader(body)), -1)
	require.NoError(t, err)
	defer resp.Body.Close()

	return resp.StatusCode, utils.Must(utils.ReadCloserToString(resp.Body))
}

// readDir returns the content of the files of a directory.
func readDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, entry := range utils.Must(os.ReadDir(dir)) {
		if !entry.IsDir() {
			files[entry.Name()] = string(utils.Must(os.ReadFile(filepath.Join(dir, entry.Name()))))
		}
	}

	return files
}

func relationField(name, target, targetField string) string {
	return `{"type":"relation","name":"` + name + `","label":"` + name + `","relation":{"schema":"` + target +
		`","field":"` + targetField + `","type":"o2m","owner":false,"optional":true}}`
}

func blogWith(fields ...string) string {
	return strings.Replace(testBlogJSON, `"fields": [`, `"fields": [`+strings.Join(fields, ",")+",", 1)
}

func TestSchemaNamesMustNotLeaveTheDirectory(t *testing.T) {
	app, _, server := createSchemaService(t, nil)
	outside := filepath.Join(filepath.Dir(app.schemaDir), "outside.json")
	require.NoError(t, os.WriteFile(outside, []byte(`{"secret":true}`), 0600))
	t.Cleanup(func() { _ = os.Remove(outside) })

	status, body := send(t, server, "POST", "/schema/export", `{"schemas":["../outside"]}`)
	assert.Equal(t, 404, status, body)
	assert.NotContains(t, body, "secret")

	for _, name := range []string{"../escaped", `..\\escaped`, "a/b", "a.b", ".hidden", ""} {
		status, body = send(t, server, "POST", "/schema", strings.Replace(testBlogJSON, `"name": "blog"`, `"name": "`+name+`"`, 1))
		assert.Contains(t, []int{400, 422}, status, name+body)

		status, body = send(t, server, "PUT", "/schema/category", `{"schema":`+strings.Replace(testCategoryJSON, `"name": "category"`, `"name": "`+name+`"`, 1)+`}`)
		assert.Contains(t, []int{400, 422}, status, name+body)
	}
	assert.NoFileExists(t, filepath.Join(filepath.Dir(app.schemaDir), "escaped.json"))
	assert.Len(t, readDir(t, app.schemaDir), 1)

	status, body = send(t, server, "POST", "/schema/export", `{}`)
	assert.Equal(t, 400, status, body)
}

func TestFailedSchemaChangesAreUndone(t *testing.T) {
	fail := false
	app, _, server := createSchemaService(t, &testSchemaSeviceConfig{
		extraSchemas: map[string]string{"tag": testTagJSON},
		reloadFn: func(*db.Changes) error {
			if fail {
				fail = false
				return errors.New("migration failed")
			}
			return nil
		},
	})
	status, body := send(t, server, "POST", "/schema", blogWith(relationField("tags", "tag", "blogs")))
	require.Equal(t, 200, status, body)
	before := readDir(t, app.schemaDir)
	post := strings.NewReplacer(`"blog"`, `"post"`, `"blogs"`, `"posts"`).Replace(testBlogJSON)

	for name, change := range map[string]func() (int, string){
		"create": func() (int, string) {
			return send(t, server, "POST", "/schema", strings.Replace(post, `"fields": [`, `"fields": [`+relationField("tag", "tag", "posts")+",", 1))
		},
		"delete": func() (int, string) { return send(t, server, "DELETE", "/schema/blog", "") },
		"import": func() (int, string) {
			writer, content := createFileBody(t, "post", post)
			require.NoError(t, writer.Close())
			req := httptest.NewRequest("POST", "/schema/import", content)
			req.Header.Set("Content-Type", writer.FormDataContentType())
			resp := utils.Must(server.Test(req, -1))
			defer resp.Body.Close()
			return resp.StatusCode, utils.Must(utils.ReadCloserToString(resp.Body))
		},
	} {
		t.Run(name, func(t *testing.T) {
			fail = true
			status, body := change()
			assert.Equal(t, 500, status)
			assert.Contains(t, body, "migration failed")
			assert.Equal(t, before, readDir(t, app.schemaDir))
			assert.Nil(t, app.Schema("tag").Field("posts"))
			assert.NotNil(t, app.Schema("tag").Field("blogs"))
		})
	}
}

func TestRejectedSchemaDoesNotChangeOthers(t *testing.T) {
	app, _, server := createSchemaService(t, nil)
	before := readDir(t, app.schemaDir)

	// The label field does not exist.
	invalid := strings.Replace(blogWith(relationField("category", "category", "blogs")), `"label_field": "name"`, `"label_field": "nope"`, 1)
	status, body := send(t, server, "POST", "/schema", invalid)
	assert.Equal(t, 422, status, body)
	assert.Nil(t, app.Schema("category").Field("blogs"))
	assert.Equal(t, before, readDir(t, app.schemaDir))
}

func TestDeleteSchemaWithRelationToSystemSchema(t *testing.T) {
	app, _, server := createSchemaService(t, nil)
	status, body := send(t, server, "POST", "/schema", blogWith(
		relationField("author", "user", "blogs"),
		`{"type":"file","name":"image","label":"Image","optional":true}`,
	))
	require.Equal(t, 200, status, body)
	require.NotNil(t, app.Schema("user").Field("blogs"))

	status, body = send(t, server, "DELETE", "/schema/blog", "")
	assert.Equal(t, 200, status, body)
	assert.Nil(t, app.Schema("user").Field("blogs"))
	assert.NoFileExists(t, filepath.Join(app.schemaDir, "blog.json"))

	status, body = send(t, server, "DELETE", "/schema/user", "")
	assert.Equal(t, 400, status, body)
	assert.NotNil(t, app.Schema("role").Field("users"))
}

func TestImportSchemaWithRelationToExistingSchema(t *testing.T) {
	app, _, server := createSchemaService(t, nil)
	writer, content := createFileBody(t, "blog", blogWith(
		relationField("category", "category", "blogs"),
		`{"type":"file","name":"image","label":"Image","optional":true}`,
	))
	require.NoError(t, writer.Close())
	req := httptest.NewRequest("POST", "/schema/import", bytes.NewReader(content.Bytes()))
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp := utils.Must(server.Test(req, -1))
	defer resp.Body.Close()
	body := utils.Must(utils.ReadCloserToString(resp.Body))
	require.Equal(t, 200, resp.StatusCode, body)
	assert.NotNil(t, app.Schema("category").Field("blogs"))
	assert.NotNil(t, app.Schema("blog").Field("image"))
	assert.Empty(t, utils.Must(os.ReadDir(app.disks[0].Root())), "temporary files must not be on a disk")
}

func TestRenameSchemaToExistingSchema(t *testing.T) {
	app, _, server := createSchemaService(t, &testSchemaSeviceConfig{extraSchemas: map[string]string{"tag": testTagJSON}})
	before := readDir(t, app.schemaDir)

	for _, name := range []string{"category", "user"} {
		status, body := send(t, server, "PUT", "/schema/tag", `{"schema":`+strings.Replace(testTagJSON, `"name": "tag"`, `"name": "`+name+`"`, 1)+`}`)
		assert.Equal(t, 400, status, body)
	}
	status, body := send(t, server, "PUT", "/schema/user", `{"schema":`+testBlogJSON+`}`)
	assert.Equal(t, 400, status, body)
	assert.Equal(t, before, readDir(t, app.schemaDir))
	assert.NoDirExists(t, "backup", "the backup must be next to the schemas")
}

func TestRejectedUpdateLeavesNoBackup(t *testing.T) {
	app, _, server := createSchemaService(t, nil)
	status, body := send(t, server, "PUT", "/schema/category", `{"schema":`+strings.Replace(testCategoryJSON, `"label_field": "name"`, `"label_field": "nope"`, 1)+`}`)
	assert.NotEqual(t, 200, status, body)
	entries, err := os.ReadDir(filepath.Join(filepath.Dir(app.schemaDir), "backup"))
	if err == nil {
		assert.Empty(t, entries)
	}
}

// The names of columns and junction tables must survive updates, or the content of
// a relation is not found anymore.
func TestUpdateKeepsTheNamesOfRelations(t *testing.T) {
	app, _, server := createSchemaService(t, &testSchemaSeviceConfig{extraSchemas: map[string]string{"tag": testTagJSON}})
	tags := strings.Replace(testBlogJSONFields["tags"], `"type": "m2m",`, `"type": "m2m", "junction_table": "legacy_tags", "source_column": "tag_id", "target_column": "blog_id",`, 1)
	category := strings.Replace(testBlogJSONFields["category"], `"type": "o2m",`, `"type": "o2m", "source_column": "cat",`, 1)
	status, body := send(t, server, "POST", "/schema", blogWith(tags, category))
	require.Equal(t, 200, status, body)

	check := func(field string) {
		t.Helper()
		relation := app.Schema("blog").Field(field).Relation
		assert.Equal(t, "legacy_tags", relation.JunctionTable)
		assert.Equal(t, []string{"tag_id", "blog_id"}, []string{relation.SourceColumn, relation.TargetColumn})
		backRef := app.Schema("tag").Field("blogs").Relation
		assert.Equal(t, "legacy_tags", backRef.JunctionTable)
		assert.Equal(t, []string{"blog_id", "tag_id"}, []string{backRef.SourceColumn, backRef.TargetColumn})
		assert.Equal(t, "cat", app.Schema("blog").Field("category").Relation.SourceColumn)
	}
	check("tags")

	// The dashboard sends the schema back that it got.
	status, body = send(t, server, "GET", "/schema/blog", "")
	require.Equal(t, 200, status, body)
	current := strings.TrimSuffix(strings.TrimPrefix(body, `{"data":`), "}")
	assert.Contains(t, current, "legacy_tags")
	status, body = send(t, server, "PUT", "/schema/blog", `{"schema":`+current+`}`)
	require.Equal(t, 200, status, body)
	check("tags")

	// A client that does not know these properties.
	status, body = send(t, server, "PUT", "/schema/blog", `{"schema":`+blogWith(testBlogJSONFields["tags"], testBlogJSONFields["category"])+`}`)
	require.Equal(t, 200, status, body)
	check("tags")
}

func TestGeneratedNamesAreNotStored(t *testing.T) {
	app, _, server := createSchemaService(t, &testSchemaSeviceConfig{extraSchemas: map[string]string{"tag": testTagJSON}})
	status, body := send(t, server, "POST", "/schema", blogWith(testBlogJSONFields["tags"], testBlogJSONFields["category"]))
	require.Equal(t, 200, status, body)
	assert.Equal(t, "blogs_tags", app.Schema("blog").Field("tags").Relation.JunctionTable)

	// A client sends generated names.
	tags := strings.Replace(testBlogJSONFields["tags"], `"type": "m2m",`, `"type": "m2m", "junction_table": "blogs_tags",`, 1)
	category := strings.Replace(testBlogJSONFields["category"], `"type": "o2m",`, `"type": "o2m", "source_column": "category_id",`, 1)
	status, body = send(t, server, "PUT", "/schema/blog", `{"schema":`+blogWith(tags, category)+`}`)
	require.Equal(t, 200, status, body)
	for name, content := range readDir(t, app.schemaDir) {
		assert.NotContains(t, content, "junction_table", name)
		assert.NotContains(t, content, "_column", name)
	}
}

// The other side of the relation would still use the old table.
func TestUpdateRefusesOtherJunctionTables(t *testing.T) {
	app, _, server := createSchemaService(t, &testSchemaSeviceConfig{extraSchemas: map[string]string{"tag": testTagJSON}})
	status, body := send(t, server, "POST", "/schema", blogWith(testBlogJSONFields["tags"], testBlogJSONFields["category"]))
	require.Equal(t, 200, status, body)

	for _, name := range []string{"junction_table", "source_column", "target_column"} {
		tags := strings.Replace(testBlogJSONFields["tags"], `"type": "m2m",`, `"type": "m2m", "`+name+`": "other",`, 1)
		status, body = send(t, server, "PUT", "/schema/blog", `{"schema":`+blogWith(tags, testBlogJSONFields["category"])+`}`)
		assert.Equal(t, 400, status, body)
		assert.Equal(t, "blogs_tags", app.Schema("blog").Field("tags").Relation.JunctionTable)
	}
}

// Two relations must not share a junction table: their links would be mixed, or
// refused by the foreign keys of the other one.
func TestJunctionTablesAreNotShared(t *testing.T) {
	photo := func(name, field, extra string) string {
		return `{"name":"` + name + `","namespace":"` + name + `s","label_field":"name","fields":[
			{"type":"string","name":"name","label":"Name"},
			{"type":"relation","name":"` + field + `","label":"Tags","optional":true,
				"relation":{"schema":"label","field":"blogs","type":"m2m","owner":false` + extra + `}}]}`
	}
	label := `{"name":"label","namespace":"labels","label_field":"name","fields":[{"type":"string","name":"name","label":"Name"}]}`
	app, _, server := createSchemaService(t, &testSchemaSeviceConfig{extraSchemas: map[string]string{"tag": testTagJSON}})
	status, body := send(t, server, "POST", "/schema", blogWith(testBlogJSONFields["tags"]))
	require.Equal(t, 200, status, body)
	status, body = send(t, server, "POST", "/schema", label)
	require.Equal(t, 200, status, body)
	files := readDir(t, app.schemaDir)

	// blog.tags and tag.blogs have the table blogs_tags.
	status, body = send(t, server, "POST", "/schema", photo("photo", "tags", ""))
	assert.Equal(t, 400, status, body)
	assert.Contains(t, body, "'blogs_tags'")
	assert.Equal(t, files, readDir(t, app.schemaDir))

	// The table of a schema.
	status, body = send(t, server, "POST", "/schema", photo("photo", "tags", `,"junction_table":"labels"`))
	assert.Equal(t, 400, status, body)
	assert.Contains(t, body, "the schema 'label'")

	status, body = send(t, server, "POST", "/schema", photo("photo", "tags", `,"junction_table":"photos_labels"`))
	assert.Equal(t, 200, status, body)

	// The same for an update, where another name is used first.
	status, body = send(t, server, "PUT", "/schema/photo", `{"schema":`+photo("photo", "marks", "")+`,"rename_fields":[]}`)
	require.Equal(t, 200, status, body)
	assert.Equal(t, "blogs_marks", app.Schema("photo").Field("marks").Relation.JunctionTable)
	files = readDir(t, app.schemaDir)
	status, body = send(t, server, "PUT", "/schema/photo", `{"schema":`+photo("photo", "tags", "")+`}`)
	assert.Equal(t, 400, status, body)
	assert.Contains(t, body, "'blogs_tags'")
	assert.Equal(t, files, readDir(t, app.schemaDir))
}

// An app can already have a junction table with the name of a schema. When the relation
// is removed, the table of that schema keeps its name.
func TestRemovedRelationKeepsTheTableOfASchema(t *testing.T) {
	relation := func(name, target, field, owner string) string {
		return `{"type":"relation","name":"` + name + `","label":"R","optional":true,"relation":{"schema":"` + target +
			`","field":"` + field + `","type":"m2m","owner":` + owner + `,"optional":true,"junction_table":"category"}}`
	}
	tagWith := strings.Replace(testTagJSON, `"fields": [`, `"fields": [`+relation("blogs", "blog", "tags", "false")+",", 1)
	reloads := 0
	app, _, server := createSchemaService(t, &testSchemaSeviceConfig{
		extraSchemas: map[string]string{"tag": tagWith, "blog": blogWith(relation("tags", "tag", "blogs", "true"))},
		reloadFn: func(changes *db.Changes) error {
			reloads++
			assert.Empty(t, changes.RemovedJunctions)
			return nil
		},
	})
	require.Equal(t, "category", app.Schema("blog").Field("tags").Relation.JunctionSchema.Name)

	status, body := send(t, server, "PUT", "/schema/blog", `{"schema":`+testBlogJSON+`}`)
	assert.Equal(t, 200, status, body)
	assert.Equal(t, 1, reloads)
	assert.False(t, app.Schema("blog").HasField("tags"))
}

// Only the builder makes junction schemas. The API and the content of such a schema are hidden.
func TestRequestsCannotSetTheJunctionFlag(t *testing.T) {
	const flag = `"is_junction_schema":true,`
	page := func(name, more string) string {
		return `{` + more + `"name":"` + name + `","namespace":"` + name + `s","label_field":"name","fields":[{"type":"string","name":"name","label":"Name"}]}`
	}
	app, _, server := createSchemaService(t, &testSchemaSeviceConfig{extraSchemas: map[string]string{
		"tag": testTagJSON, "flagged": page("flagged", flag),
	}})
	check := func(name string, want bool) {
		t.Helper()
		assert.Equal(t, want, app.Schema(name).IsJunctionSchema)
		assert.Equal(t, want, strings.Contains(readDir(t, app.schemaDir)[name+".json"], "is_junction_schema"))
	}

	status, body := send(t, server, "POST", "/schema", page("page", flag))
	require.Equal(t, 200, status, body)
	check("page", false)
	status, body = send(t, server, "PUT", "/schema/page", `{"schema":`+page("page", flag)+`}`)
	require.Equal(t, 200, status, body)
	check("page", false)

	form, content := createFileBody(t, "book", page("book", flag))
	require.NoError(t, form.Close())
	request := httptest.NewRequest("POST", "/schema/import", content)
	request.Header.Add("Content-Type", form.FormDataContentType())
	response, err := server.Test(request)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, 200, response.StatusCode)
	check("book", false)

	// A file can have it, and a request does not change it.
	status, body = send(t, server, "PUT", "/schema/flagged", `{"schema":`+page("flagged", "")+`}`)
	require.Equal(t, 200, status, body)
	check("flagged", true)
}
