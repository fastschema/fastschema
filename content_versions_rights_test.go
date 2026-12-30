package fastschema_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The getters depend on a field with a redacted name, an excluded one, a timestamp, and one that
// versions have.
const guardedSchema = `{"name": "doc", "namespace": "docs", "label_field": "title", "versions": {"exclude": ["restricted"]}, "fields": [
	{"type": "string", "name": "title", "label": "Title"},
	{"type": "string", "name": "by_name", "label": "A", "optional": true, "getter": "$args.Entity.Get('is_secret') == true ? $undefined : $args.Value"},
	{"type": "string", "name": "by_excluded", "label": "B", "optional": true, "getter": "$args.Entity.Get('restricted') == true ? $undefined : $args.Value"},
	{"type": "string", "name": "by_time", "label": "C", "optional": true, "getter": "$args.Entity.Get('created_at') != nil ? $undefined : $args.Value"},
	{"type": "string", "name": "by_level", "label": "D", "optional": true, "getter": "$args.Entity.Get('level') == 9 ? $undefined : $args.Value"},
	{"type": "int", "name": "level", "label": "Level", "optional": true},
	{"type": "bool", "name": "is_secret", "label": "Is secret", "optional": true},
	{"type": "bool", "name": "restricted", "label": "Restricted", "optional": true},
	{"type": "json", "name": "settings", "label": "Settings", "optional": true}
]}`

func withGuarded(t *testing.T) func(config *fs.Config) {
	return func(config *fs.Config) {
		require.NoError(t, utils.WriteFile(config.Dir+"/data/schemas/doc.json", guardedSchema))
	}
}

func (a *versionsApp) docReader() string {
	return a.role("doc_reader", map[string]string{"api.content.doc.detail": "allow", "api.content.doc.versions": "allow"})
}

// What the getters hide in the record is hidden in its versions too, whatever they depend on.
func TestContentVersionsHideLikeTheRecord(t *testing.T) {
	a := newVersionsApp(t, withGuarded(t))
	guarded := map[string]any{"title": "t", "by_name": "one", "by_excluded": "one", "by_time": "one", "is_secret": true, "restricted": true}
	hidden, open := a.create("doc", guarded), a.create("doc", map[string]any{"title": "t", "by_name": "one", "by_excluded": "one"})
	reader := a.docReader()
	for _, id := range []string{hidden, open} {
		a.ok("PUT", "/api/content/doc/"+id, map[string]any{"by_name": "two", "by_excluded": "two", "by_time": "two"})
	}

	path := "/api/content/doc/" + hidden
	record := a.send("GET", path, reader, nil).object()
	version := a.send("GET", path+"/versions/1", reader, nil).object()["data"].(map[string]any)
	assert.Equal(t, "t", version["title"])
	for _, name := range []string{"by_name", "by_excluded", "by_time"} {
		require.NotContains(t, record, name)
		assert.NotContains(t, version, name)
	}
	assert.Empty(t, a.send("GET", path+"/versions/1?compare=2", reader, nil).object()["changed"])

	path = "/api/content/doc/" + open
	version = a.send("GET", path+"/versions/1", reader, nil).object()["data"].(map[string]any)
	assert.Equal(t, "one", version["by_name"])
	assert.Equal(t, "one", version["by_excluded"])
	assert.NotContains(t, version, "is_secret", "it is not stored")
	assert.NotContains(t, version, "created_at")
	assert.Equal(t, []any{"by_name", "by_excluded"}, a.send("GET", path+"/versions/1?compare=2", reader, nil).object()["changed"])
}

// A field that the record hides now stays hidden in the versions from before that.
func TestContentVersionsHideWhatIsHiddenNow(t *testing.T) {
	a := newVersionsApp(t, withGuarded(t))
	id := a.create("doc", map[string]any{"title": "t", "by_level": "one", "level": 1})
	path, reader := "/api/content/doc/"+id, a.docReader()
	a.ok("PUT", path, map[string]any{"by_level": "two"})
	changed := func() any { return a.send("GET", path+"/versions/1?compare=2", reader, nil).object()["changed"] }
	assert.Equal(t, []any{"by_level"}, changed())

	a.ok("PUT", path, map[string]any{"level": 9})
	assert.NotContains(t, a.send("GET", path+"/versions/1", reader, nil).object()["data"], "by_level")
	assert.Empty(t, changed())
}

// The hooks of the queries see a version as a complete record.
func TestContentVersionsWithQueryHooks(t *testing.T) {
	a := newVersionsApp(t, withGuarded(t))
	a.OnPostDBQuery(func(_ context.Context, option *db.QueryOption, records []*entity.Entity) ([]*entity.Entity, error) {
		for _, record := range records {
			if option.Schema != nil && option.Schema.Name == "doc" && record != nil && record.Get("restricted") == true {
				record.Delete("title")
			}
		}
		return records, nil
	})
	restricted, open := a.create("doc", map[string]any{"title": "a", "restricted": true}), a.create("doc", map[string]any{"title": "a"})
	for id, visible := range map[string]bool{restricted: false, open: true} {
		path := "/api/content/doc/" + id
		a.ok("PUT", path, map[string]any{"title": "b"})
		_, inRecord := a.ok("GET", path, nil).object()["title"]
		require.Equal(t, visible, inRecord)
		_, inVersion := a.ok("GET", path+"/versions/1", nil).object()["data"].(map[string]any)["title"]
		assert.Equal(t, visible, inVersion)
		assert.Equal(t, visible, len(a.ok("GET", path+"/versions/1?compare=2", nil).object()["changed"].([]any)) == 1)
	}
}

// A JSON value with a token somewhere in it is not stored at all.
func TestContentVersionsWithoutTokens(t *testing.T) {
	a := newVersionsApp(t, withGuarded(t))
	id := a.create("doc", map[string]any{"title": "t", "settings": map[string]any{"list": []any{map[string]any{"token": "token-value"}}}})
	a.ok("PUT", "/api/content/doc/"+id, map[string]any{"settings": map[string]any{"size": 1}})
	versions := a.stored(id)
	require.Len(t, versions, 2)
	assert.NotContains(t, versions[0].Data, "token-value")
	assert.NotContains(t, versionData(t, versions[0]), "settings")
	assert.Equal(t, map[string]any{"size": 1.0}, versionData(t, versions[1])["settings"])
}

// Only a root user can delete versions and see their size, whatever the role allows.
func TestContentVersionsForRoot(t *testing.T) {
	a := newVersionsApp(t)
	path := "/api/content/post/" + a.create("post", map[string]any{"title": "a"})
	a.ok("PUT", path, map[string]any{"title": "b"})
	assert.Equal(t, 403, a.send("DELETE", path+"/versions", a.user, nil).status)

	for token, visible := range map[string]bool{a.user: false, a.root: true} {
		list := a.send("GET", path+"/versions", token, nil)
		require.Equal(t, 200, list.status)
		_, inList := list.get("items", 0).(map[string]any)["size"]
		_, inVersion := a.send("GET", path+"/versions/1", token, nil).object()["size"]
		assert.Equal(t, visible, inList)
		assert.Equal(t, visible, inVersion)
		assert.NotContains(t, list.body, "draft")
	}
}

// A version over the limit has no data.
func TestContentVersionsOverTheSize(t *testing.T) {
	a := newVersionsApp(t, func(config *fs.Config) { config.ContentConfig = &fs.ContentConfig{VersionMaxSize: 200} })
	id := a.create("post", map[string]any{"title": "a", "body": fmt.Sprintf("%0300d", 7)})
	path := "/api/content/post/" + id
	a.ok("PUT", path, map[string]any{"body": "short"})
	versions := a.stored(id)
	require.Len(t, versions, 2)
	assert.Empty(t, versions[0].Data)
	assert.Greater(t, versions[0].Size, int64(300))
	assert.NotEmpty(t, versions[1].Data)

	assert.Nil(t, a.ok("GET", path+"/versions/1", nil).object()["data"])
	refused := a.send("POST", path+"/versions/1/restore", a.user, nil)
	assert.Equal(t, 422, refused.status)
	assert.NotContains(t, refused.body, fmt.Sprint(versions[0].Size))
	assert.Contains(t, a.send("POST", path+"/versions/1/restore", a.root, nil).body, fmt.Sprint(versions[0].Size))
}

// A field that versions do not store can change too. The answer tells that, but not the name of
// a field that the caller does not see, or that has a secret name.
func TestContentVersionsOfFieldsThatAreNotStored(t *testing.T) {
	a := newVersionsApp(t, withGuarded(t), func(config *fs.Config) {
		// The reader must not see the excluded field of the second schema.
		content := []byte(guardedSchema)
		data := map[string]any{}
		require.NoError(t, json.Unmarshal(content, &data))
		data["name"], data["namespace"] = "memo", "memos"
		for _, field := range data["fields"].([]any) {
			if field := field.(map[string]any); field["name"] == "restricted" {
				field["getter"] = "$context.User() != nil && $context.User().IsRoot() ? $args.Value : $undefined"
			}
		}
		require.NoError(t, utils.WriteFile(config.Dir+"/data/schemas/memo.json", string(utils.Must(json.Marshal(data)))))
	})
	reader := a.role("both_reader", map[string]string{
		"api.content.doc.detail": "allow", "api.content.doc.versions": "allow", "api.content.memo.detail": "allow", "api.content.memo.versions": "allow",
	})

	for _, schema := range []string{"doc", "memo"} {
		id := a.create(schema, map[string]any{"title": "t"})
		path := "/api/content/" + schema + "/" + id
		for number, change := range []map[string]any{
			{"restricted": true}, {"title": "a"}, {"is_secret": true}, {"title": "b"},
			{"settings": map[string]any{"token": "a"}}, {"settings": map[string]any{"token": "b"}}, {"title": "u"},
		} {
			answer := a.send("PUT", fmt.Sprintf("%s?base_version=%d", path, number+1), a.root, change)
			require.Equal(t, 200, answer.status, answer.body)
			assert.Equal(t, fmt.Sprint(number+2), answer.header.Get("X-Content-Version"))
			assert.Equal(t, 409, a.send("PUT", fmt.Sprintf("%s?base_version=%d", path, number+1), a.root, change).status)
		}
		a.ok("PUT", path, map[string]any{"title": "u", "restricted": true, "settings": map[string]any{"token": "b"}})
		assert.Equal(t, "1 create, 2 update, 3 update, 4 update, 5 update, 6 update, 7 update, 8 update", a.steps(id), "the last one has changed nothing")
		for _, version := range a.stored(id) {
			for _, secret := range []string{"is_secret", "token", "restricted", "settings"} {
				if secret == "restricted" && version.Number == 2 || secret == "settings" && (version.Number < 6 || version.Number > 7) {
					continue // the name of the excluded field, and the value null
				}
				assert.NotContains(t, version.Data+version.NotStored, secret, "version %d", version.Number)
			}
		}

		compare := func(from, to, token string) map[string]any {
			return a.send("GET", path+"/versions/"+from+"?compare="+to, token, nil).object()
		}
		fields := any([]any{"restricted"})
		assert.Equal(t, fields, compare("1", "2", a.root)["not_stored_fields"])
		if schema == "memo" {
			fields = nil
		}
		for _, versions := range [][2]string{{"1", "2"}, {"2", "1"}, {"1", "current"}} {
			changes := compare(versions[0], versions[1], reader)
			assert.Equal(t, true, changes["not_stored"])
			assert.Equal(t, fields, changes["not_stored_fields"], versions)
		}
		changes := compare("3", "4", a.root)
		assert.Empty(t, changes["changed"])
		assert.Equal(t, true, changes["not_stored"])
		assert.NotContains(t, changes, "not_stored_fields", "its name is a secret")
		changes = compare("6", "7", a.root)
		assert.Empty(t, changes["changed"])
		assert.Equal(t, true, changes["not_stored"])
		assert.NotContains(t, changes, "not_stored_fields")
		changes = compare("7", "8", a.root)
		assert.Equal(t, []any{"title"}, changes["changed"])
		assert.NotContains(t, changes, "not_stored")
	}
}
