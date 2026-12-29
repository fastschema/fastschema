package fastschema_test

import (
	"encoding/json"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every saved change has one version, and a save that changes nothing has none.
func TestContentVersionsOfChanges(t *testing.T) {
	a := newVersionsApp(t)
	one, two := a.create("tag", map[string]any{"name": "one"}), a.create("tag", map[string]any{"name": "two"})
	id := a.create("post", map[string]any{
		"title": "a", "note": "note-value", "api_token": "token-value", "hidden": "hidden-value", "tags": []map[string]any{{"id": one}},
	})
	path := "/api/content/post/" + id
	a.ok("PUT", path, map[string]any{"title": "b"})
	a.ok("PUT", path, map[string]any{"title": "b"})
	a.ok("PUT", path, map[string]any{"tags": []map[string]any{{"id": two}}})
	a.ok("PUT", path, map[string]any{"note": "other", "api_token": "other"})
	assert.Equal(t, "1 create, 2 update, 3 update", a.steps(id))

	versions := a.stored(id)
	require.Len(t, versions, 3)
	for _, version := range versions {
		assert.NotContains(t, version.Data, "note")
		assert.NotContains(t, version.Data, "token")
		assert.Equal(t, "user", version.ActorType)
		assert.NotNil(t, version.ActorID)
		assert.Equal(t, int64(len(version.Data)), version.Size)
	}
	first := versionData(t, versions[0])
	assert.Equal(t, map[string]any{
		"title": "a", "body": nil, "views": nil, "hidden": "hidden-value", "main_id": nil, "tags": []any{one},
	}, first)
	assert.Equal(t, []any{two}, versionData(t, versions[2])["tags"])
	assert.Empty(t, a.stored(one), "tag has no versions")

	a.ok("DELETE", path, nil)
	assert.Empty(t, a.stored(id))
}

func (r webhookResponse) object() map[string]any {
	data, _ := r.data.(map[string]any)
	return data
}

func TestContentVersionsRead(t *testing.T) {
	a := newVersionsApp(t)
	one, two := a.create("tag", map[string]any{"name": "one"}), a.create("tag", map[string]any{"name": "two"})
	id := a.create("post", map[string]any{"title": "a", "views": 1, "hidden": "x", "main": map[string]any{"id": one}})
	path := "/api/content/post/" + id
	a.ok("PUT", path, map[string]any{"title": "b", "hidden": "y", "tags": []map[string]any{{"id": two}}})
	a.ok("PUT", path, map[string]any{"views": 2})

	list := a.ok("GET", path+"/versions?limit=2", nil).object()
	assert.EqualValues(t, 3, list["total"])
	assert.EqualValues(t, 2, list["last_page"])
	items := list["items"].([]any)
	require.Len(t, items, 2)
	newest := items[0].(map[string]any)
	assert.EqualValues(t, 3, newest["number"])
	assert.Equal(t, "update", newest["action"])
	assert.Equal(t, "user", newest["actor_type"])
	assert.NotContains(t, newest, "data")

	first := a.ok("GET", path+"/versions/1", nil).object()
	assert.Equal(t, map[string]any{"title": "a", "body": nil, "views": 1.0, "main_id": one, "tags": []any{}}, first["data"])

	changes := a.ok("GET", path+"/versions/1?compare=2", nil).object()
	assert.Equal(t, []any{"title", "tags"}, changes["changed"])
	assert.Equal(t, map[string]any{
		"title": map[string]any{"old": "a", "new": "b"}, "tags": map[string]any{"old": []any{}, "new": []any{two}},
	}, changes["changes"])
	assert.Equal(t, []any{"title", "views", "tags"}, a.ok("GET", path+"/versions/1?compare=current", nil).object()["changed"])

	for url, status := range map[string]int{
		path + "/versions/9": 404, path + "/versions/x": 400, path + "/versions/1?compare=9": 404, path + "/versions/1?compare=x": 400,
		"/api/content/post/" + one + "/versions": 404, "/api/content/tag/" + one + "/versions": 400,
	} {
		assert.Equal(t, status, a.send("GET", url, a.root, nil).status, url)
	}

	assert.EqualValues(t, 2, a.ok("DELETE", path+"/versions", nil).object()["deleted"])
	assert.Equal(t, "3 update", a.steps(id))
	a.ok("PUT", path, map[string]any{"views": 3})
	assert.Equal(t, "3 update, 4 update", a.steps(id))
}

// Two editors have loaded the same record.
func TestContentVersionsConflict(t *testing.T) {
	a := newVersionsApp(t)
	tag := a.create("tag", map[string]any{"name": "one"})
	id := a.create("post", map[string]any{"title": "a"})
	path := "/api/content/post/" + id

	assert.Equal(t, "1", a.ok("GET", path, nil).header.Get("X-Content-Version"))
	assert.Empty(t, a.ok("GET", "/api/content/tag/"+tag, nil).header.Get("X-Content-Version"))
	assert.Equal(t, "2", a.ok("PUT", path+"?base_version=1", map[string]any{"title": "b"}).header.Get("X-Content-Version"))

	refused := a.send("PUT", path+"?base_version=1", a.root, map[string]any{"title": "c"})
	require.Equal(t, 409, refused.status)
	answer := struct{ Error map[string]any }{}
	require.NoError(t, json.Unmarshal([]byte(refused.body), &answer))
	reason := answer.Error
	assert.Equal(t, "version_conflict", reason["code"])
	data := reason["data"].(map[string]any)
	assert.EqualValues(t, 2, data["version"])
	assert.Equal(t, "user", data["actor_type"])
	assert.NotEmpty(t, data["actor_id"])
	assert.NotEmpty(t, data["created_at"])

	assert.Equal(t, 409, a.sendIfMatch(path, `"1"`, map[string]any{"title": "c"}).status)
	assert.Equal(t, 400, a.sendIfMatch(path, `"x"`, map[string]any{"title": "c"}).status)
	assert.Equal(t, 200, a.sendIfMatch(path, `"2"`, map[string]any{"title": "c"}).status)
	assert.Equal(t, 200, a.sendIfMatch("/api/content/tag/"+tag, `"x"`, map[string]any{"name": "b"}).status)
	assert.Equal(t, 400, a.send("PUT", "/api/content/tag/"+tag+"?base_version=1", a.root, map[string]any{"name": "c"}).status)
	assert.Equal(t, "1 create, 2 update, 3 update", a.steps(id))
	assert.Equal(t, "c", a.ok("GET", path, nil).text("title"))
}

func TestContentVersionsRestore(t *testing.T) {
	a := newVersionsApp(t)
	one, two := a.create("tag", map[string]any{"name": "one"}), a.create("tag", map[string]any{"name": "two"})
	id := a.create("post", map[string]any{
		"title": "a", "note": "n", "hidden": "x", "views": 5, "main": map[string]any{"id": one}, "tags": []map[string]any{{"id": one}, {"id": two}},
	})
	path := "/api/content/post/" + id
	a.ok("PUT", path, map[string]any{
		"title": "b", "body": "text", "note": "m", "views": 6, "main": map[string]any{"id": two}, "tags": map[string]any{"$clear": true},
	})

	restored := []any{"title", "body", "views", "main_id", "tags"}
	dry := a.ok("POST", path+"/versions/1/restore?dry_run=true", nil).object()
	assert.ElementsMatch(t, restored, dry["restored"])
	assert.EqualValues(t, 2, dry["version"])
	assert.Equal(t, "1 create, 2 update", a.steps(id))
	assert.Equal(t, "b", a.ok("GET", path, nil).text("title"))

	partly := a.ok("POST", path+"/versions/1/restore?fields=views", nil).object()
	assert.Equal(t, []any{"views"}, partly["restored"])
	assert.EqualValues(t, 3, partly["version"])

	a.ok("DELETE", "/api/content/tag/"+one, nil)
	full := a.ok("POST", path+"/versions/1/restore", nil).object()
	assert.ElementsMatch(t, []any{"title", "body", "main_id", "tags"}, full["restored"])
	assert.ElementsMatch(t, []any{
		map[string]any{"field": "hidden", "reason": "hidden"},
		map[string]any{"field": "main_id", "reason": "related_missing"},
		map[string]any{"field": "tags", "reason": "related_missing"},
	}, full["skipped"])

	versions := a.stored(id)
	assert.Equal(t, "1 create, 2 update, 3 restore, 4 restore", a.steps(id))
	assert.EqualValues(t, 1, versions[3].RestoredFrom)
	assert.Equal(t, map[string]any{
		"title": "a", "body": nil, "views": 5.0, "hidden": "x", "main_id": nil, "tags": []any{two},
	}, versionData(t, versions[3]))

	again := a.ok("POST", path+"/versions/4/restore", nil).object()
	assert.Empty(t, again["restored"])
	assert.Equal(t, 409, a.send("POST", path+"/versions/1/restore?base_version=1", a.root, nil).status)
	assert.Equal(t, 400, a.send("POST", path+"/versions/1/restore?fields=nope", a.root, nil).status)
	assert.Len(t, a.stored(id), 4)
}

// A version shows no more than the record, and a restore can do no more than an update.
func TestContentVersionsPermissions(t *testing.T) {
	a := newVersionsApp(t)
	tag := a.create("tag", map[string]any{"name": "one"})
	id := a.create("post", map[string]any{"title": "a", "hidden": "secret-value", "tags": []map[string]any{{"id": tag}}})
	path := "/api/content/post/" + id
	a.ok("PUT", path, map[string]any{"title": "b", "hidden": "other-value"})

	const allow = "allow"
	onlyVersions := a.role("only_versions", map[string]string{"api.content.post.versions": allow, "api.content.post.restore": allow})
	reader := a.role("reader", map[string]string{"api.content.post.versions": allow, "api.content.post.detail": allow})
	onlyDetail := a.role("only_detail", map[string]string{"api.content.post.detail": allow})
	restorer := a.role("restorer", map[string]string{
		"api.content.post.versions": allow, "api.content.post.detail": allow, "api.content.post.restore": allow,
	})
	// The rule of the update must see the values of the version as the payload.
	limited := a.role("limited", map[string]string{
		"api.content.post.versions": allow, "api.content.post.detail": allow, "api.content.post.restore": allow,
		"api.content.post.update": `$context.Payload().Get("title") != "a"`,
	})
	otherRecord := a.role("other_record", map[string]string{
		"api.content.post.versions": allow, "api.content.post.detail": `$context.Arg("id") == "` + tag + `"`,
	})

	for _, item := range []struct {
		name, method, url, token string
		status                   int
	}{
		{"versions without the record", "GET", "/versions", onlyVersions, 404},
		{"version without the record", "GET", "/versions/1", onlyVersions, 404},
		{"restore without the record", "POST", "/versions/1/restore", onlyVersions, 404},
		{"record without versions", "GET", "/versions", onlyDetail, 403},
		{"one version", "GET", "/versions/1", onlyDetail, 403},
		{"guest", "GET", "/versions", "", 401},
		{"rule of the record", "GET", "/versions/1", otherRecord, 404},
		{"reader restores", "POST", "/versions/1/restore", reader, 403},
		{"restore without update", "POST", "/versions/1/restore", restorer, 403},
		{"dry run without update", "POST", "/versions/1/restore?dry_run=true", restorer, 403},
		{"rule of the update", "POST", "/versions/1/restore", limited, 403},
		{"allowed by the rule", "POST", "/versions/2/restore", limited, 200},
		{"delete", "DELETE", "/versions", restorer, 403},
	} {
		assert.Equal(t, item.status, a.send(item.method, path+item.url, item.token, nil).status, item.name)
	}

	version := a.send("GET", path+"/versions/1", reader, nil)
	require.Equal(t, 200, version.status)
	data := version.object()["data"].(map[string]any)
	assert.Equal(t, "a", data["title"])
	assert.NotContains(t, data, "tags", "the caller cannot read tags")
	assert.NotContains(t, data, "hidden")
	changes := a.send("GET", path+"/versions/1?compare=2", reader, nil).object()
	assert.Equal(t, []any{"title"}, changes["changed"])
}

// An excluded field that gets another name must not get into the next version.
func TestContentVersionsOfRenamedFields(t *testing.T) {
	a := newVersionsApp(t)
	id := a.create("post", map[string]any{"title": "a", "note": "note-value", "body": "text"})
	schemaData := a.ok("GET", "/api/schema/post", nil).object()
	fields := schemaData["fields"].([]any)
	for _, item := range fields {
		field := item.(map[string]any)
		switch field["name"] {
		case "note":
			field["name"] = "remark"
		case "body":
			field["name"] = "text"
		}
	}
	a.ok("PUT", "/api/schema/post", map[string]any{
		"schema": schemaData, "rename_fields": []map[string]any{{"from": "note", "to": "remark"}, {"from": "body", "to": "text"}},
	})
	assert.Equal(t, []any{"remark"}, a.ok("GET", "/api/schema/post", nil).get("versions", "exclude"))

	path := "/api/content/post/" + id
	a.ok("PUT", path, map[string]any{"title": "b", "text": "changed"})
	for _, version := range a.stored(id) {
		assert.NotContains(t, version.Data, "note-value")
	}
	// A renamed field counts as removed.
	restored := a.ok("POST", path+"/versions/1/restore", nil).object()
	assert.Equal(t, []any{"title"}, restored["restored"])
	assert.Contains(t, restored["skipped"], map[string]any{"field": "body", "reason": "field_removed"})
	assert.Contains(t, restored["skipped"], map[string]any{"field": "text", "reason": "not_in_version"})
	assert.Equal(t, "changed", a.ok("GET", path, nil).text("text"))
}

func TestContentVersionsResources(t *testing.T) {
	a := newVersionsApp(t)
	list, err := json.Marshal(a.ResourcesList())
	require.NoError(t, err)
	assert.Contains(t, string(list), "api.content.post.versions")
	assert.Contains(t, string(list), "api.content.post.restore")
	assert.NotContains(t, string(list), "api.content.post.versions-delete")
	assert.NotContains(t, string(list), "api.content.tag.versions")
	content, err := a.CreateOpenAPISpec()
	require.NoError(t, err)
	assert.Contains(t, string(content), "/api/content/post/{id}/versions/{number}/restore")
	assert.NotContains(t, string(content), "/api/content/tag/{id}/versions")
}

// The audit log tells a restore from another update.
func TestContentVersionsAudit(t *testing.T) {
	a := newVersionsApp(t)
	id := a.create("post", map[string]any{"title": "a"})
	a.ok("PUT", "/api/content/post/"+id, map[string]any{"title": "b"})
	a.ok("POST", "/api/content/post/"+id+"/versions/1/restore", nil)
	entries, err := db.Builder[*fs.Activity](a.DB()).Where(db.EQ("record_id", id)).Get(t.Context())
	require.NoError(t, err)
	actions := []string{}
	for _, entry := range entries {
		actions = append(actions, entry.Action)
	}
	assert.ElementsMatch(t, []string{"create", "update", "restore"}, actions)
}
