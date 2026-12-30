package fastschema_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (a *versionsApp) withHeader(method, path, name, value, body string) webhookResponse {
	a.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.root)
	req.Header.Set(name, value)
	return a.do(req)
}

// A client that names a version relies on the check. Where there is none, the answer is an error.
func TestContentVersionsBaseIsNeverIgnored(t *testing.T) {
	a := newVersionsApp(t)
	id, tag := a.create("post", map[string]any{"title": "a"}), a.create("tag", map[string]any{"name": "a"})
	filter := `filter={"id":"` + id + `"}`
	body := map[string]any{"title": "b"}

	for _, base := range []string{"base_version=1", "base_version=x", "base_version="} {
		assert.Equal(t, 400, a.send("PUT", "/api/content/post/update?"+base+"&"+filter, a.root, body).status, base)
		assert.Equal(t, 400, a.send("DELETE", "/api/content/post/delete?"+base+"&"+filter, a.root, nil).status, base)
	}
	assert.Equal(t, 400, a.withHeader("PUT", "/api/content/post/update?"+filter, "If-Match", `"1"`, `{"title":"b"}`).status)
	assert.Equal(t, 400, a.withHeader("DELETE", "/api/content/post/delete?"+filter, "If-Match", `"1"`, "").status)
	assert.Equal(t, 400, a.send("PUT", "/api/content/post/"+id+"?base_version=", a.root, body).status)
	assert.Equal(t, 400, a.send("POST", "/api/content/post/"+id+"/versions/1/restore?base_version=", a.root, nil).status)
	assert.Equal(t, 400, a.send("DELETE", "/api/content/tag/"+tag+"?base_version=1", a.root, nil).status)
	assert.Equal(t, "1 create", a.steps(id))

	// Other schemas have always ignored the header.
	tags := `filter={"id":"` + tag + `"}`
	assert.Equal(t, 200, a.withHeader("PUT", "/api/content/tag/update?"+tags, "If-Match", `"1"`, `{"name":"b"}`).status)
	assert.Equal(t, 200, a.withHeader("DELETE", "/api/content/tag/delete?"+tags, "If-Match", `"1"`, "").status)
	assert.Equal(t, 200, a.withHeader("PUT", "/api/content/post/update?"+filter, "If-Match", "*", `{"title":"b"}`).status)
}

func TestContentVersionsDeleteWithBase(t *testing.T) {
	for _, soft := range []bool{false, true} {
		t.Run(fmt.Sprintf("soft %v", soft), func(t *testing.T) {
			a := newVersionsApp(t, func(config *fs.Config) {
				config.DBConfig = &db.Config{Driver: "sqlite", Name: config.Dir + "/test.db", UseSoftDeletes: soft}
			})
			id := a.create("post", map[string]any{"title": "a"})
			path := "/api/content/post/" + id
			a.ok("PUT", path, map[string]any{"title": "b"})

			refused := a.send("DELETE", path+"?base_version=1", a.root, nil)
			assert.Equal(t, 409, refused.status, refused.body)
			assert.Contains(t, refused.body, "version_conflict")
			assert.Equal(t, 409, a.withHeader("DELETE", path, "If-Match", `"1"`, "").status)
			assert.Equal(t, "b", a.ok("GET", path, nil).text("title"))
			assert.Equal(t, "1 create, 2 update", a.steps(id))

			a.ok("DELETE", path+"?base_version=2", nil)
			assert.Equal(t, 404, a.send("GET", path, a.root, nil).status)
		})
	}
}

// A hook that changes the same record is part of the request of the client.
func TestContentVersionsWithHooksOnTheSameRecord(t *testing.T) {
	a := newVersionsApp(t)
	id := a.create("post", map[string]any{"title": "a", "views": 0})
	path, views, inHook := "/api/content/post/"+id, 0, false
	update := func(ctx context.Context, s *schema.Schema) error {
		if s.Name != "post" || inHook {
			return nil
		}
		inHook = true
		defer func() { inHook = false }()
		views++
		_, err := db.Builder[*entity.Entity](a.DB(), "post").Where(db.EQ("id", id)).Update(ctx, entity.New().Set("views", views))
		return err
	}
	a.OnPreDBUpdate(func(ctx context.Context, s *schema.Schema, _ *[]*db.Predicate, _ *entity.Entity) error {
		return update(ctx, s)
	})
	a.OnPostDBUpdate(func(ctx context.Context, s *schema.Schema, _ *[]*db.Predicate, _ *entity.Entity, _ []*entity.Entity, _ int) error {
		return update(ctx, s)
	})

	version := "1"
	for number, title := range []string{"b", "c"} {
		saved := a.send("PUT", path+"?base_version="+version, a.root, map[string]any{"title": title})
		require.Equal(t, 200, saved.status, saved.body)
		version = saved.header.Get("X-Content-Version")
		assert.Equal(t, fmt.Sprint(4+3*number), version)
	}
	// The change of the hook must not hide the one of somebody else.
	assert.Equal(t, 409, a.send("PUT", path+"?base_version=1", a.root, map[string]any{"title": "d"}).status)

	before := len(a.stored(id))
	restored := a.ok("POST", path+"/versions/1/restore?fields=title", nil)
	versions := a.stored(id)
	require.Len(t, versions, before+3)
	actions := []string{}
	for _, item := range versions[before:] {
		actions = append(actions, item.Action)
	}
	assert.Equal(t, []string{"update", "restore", "update"}, actions)
	assert.EqualValues(t, 1, versions[before+1].RestoredFrom)
	assert.EqualValues(t, versions[before+2].Number, restored.object()["version"])
	assert.Equal(t, fmt.Sprint(versions[before+2].Number), restored.header.Get("X-Content-Version"))
}

// Other headers that the app shows to a browser stay.
func TestContentVersionsExposeTheirHeader(t *testing.T) {
	a := newVersionsApp(t)
	id := a.create("post", map[string]any{"title": "a"})
	expose := func(c fs.Context) { c.Header("Access-Control-Expose-Headers", "X-Own") }
	a.OnPreResolve(func(c fs.Context) error { expose(c); return nil })
	for _, answer := range []webhookResponse{
		a.ok("GET", "/api/content/post/"+id, nil), a.ok("PUT", "/api/content/post/"+id, map[string]any{"title": "b"}),
		a.ok("POST", "/api/content/post/"+id+"/versions/1/restore", nil),
	} {
		header := strings.Join(answer.header.Values("Access-Control-Expose-Headers"), ", ")
		assert.Contains(t, header, "X-Own")
		assert.Contains(t, header, "X-Content-Version")
	}
}

// The report of a restore needs one more read. If it fails, the change is still saved.
func TestContentVersionsRestoreWithoutReport(t *testing.T) {
	a := newVersionsApp(t)
	id := a.create("post", map[string]any{"title": "a"})
	path := "/api/content/post/" + id
	a.ok("PUT", path, map[string]any{"title": "b"})
	a.OnPostDBUpdate(func(ctx context.Context, s *schema.Schema, _ *[]*db.Predicate, _ *entity.Entity, _ []*entity.Entity, _ int) error {
		if s.Name != "post" {
			return nil
		}
		_, err := a.DB().Exec(ctx, "ALTER TABLE posts RENAME TO posts_away")
		return err
	})
	answer := a.send("POST", path+"/versions/1/restore", a.root, nil)
	assert.Equal(t, 200, answer.status, answer.body)
	assert.Equal(t, []any{"title"}, answer.object()["restored"])
	assert.NotEmpty(t, a.logged("cannot be compared"))
}

func TestContentVersionsRestoreOfInvalidValues(t *testing.T) {
	a := newVersionsApp(t)
	id := a.create("post", map[string]any{"title": "a", "views": 1})
	path := "/api/content/post/" + id
	a.ok("PUT", path, map[string]any{"title": "b", "views": 20})
	data := a.ok("GET", "/api/schema/post", nil).object()
	for _, item := range data["fields"].([]any) {
		if field := item.(map[string]any); field["name"] == "views" {
			field["validation"] = map[string]any{"min": 10}
		}
	}
	a.ok("PUT", "/api/schema/post", map[string]any{"schema": data})

	restored := a.ok("POST", path+"/versions/1/restore", nil)
	assert.Equal(t, []any{"title"}, restored.object()["restored"])
	assert.Contains(t, restored.object()["skipped"], map[string]any{"field": "views", "reason": "invalid"})
	assert.Equal(t, "3", restored.header.Get("X-Content-Version"))
	assert.EqualValues(t, 20, a.ok("GET", path, nil).get("views"))
}

// Old versions go away without a command.
func TestContentVersionsAreCleanedUp(t *testing.T) {
	a := newVersionsApp(t, func(config *fs.Config) { config.ContentConfig = &fs.ContentConfig{VersionsMaxAge: 5} })
	id := a.create("post", map[string]any{"title": "a"})
	a.ok("PUT", "/api/content/post/"+id, map[string]any{"title": "b"})
	_, err := a.DB().Exec(t.Context(), "UPDATE _content_versions SET created_at = ?", time.Now().UTC().AddDate(0, 0, -10))
	require.NoError(t, err)
	a.start()
	require.Eventually(t, func() bool { return a.steps(id) == "2 update" }, patience, 20*time.Millisecond)
}

// The routes of versions are only in the document if there is something to use them for.
func TestContentVersionsInOpenAPI(t *testing.T) {
	without := &versionsApp{newWebhookApp(t)}
	content, err := without.CreateOpenAPISpec()
	require.NoError(t, err)
	assert.NotContains(t, string(content), "/versions")

	content, err = newVersionsApp(t).CreateOpenAPISpec()
	require.NoError(t, err)
	assert.Contains(t, string(content), `"/api/content/{schema}/{id}/versions"`)
	generic := string(content)[strings.Index(string(content), `"/api/content/{schema}/{id}/versions/{number}"`):]
	generic = generic[:strings.Index(generic, `"/api/`+"file")]
	for _, name := range []string{"compare", "dry_run", "fields", "base_version"} {
		assert.Contains(t, generic, `"name": "`+name+`"`)
	}
}
