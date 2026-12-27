package fastschema_test

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyManagement(t *testing.T) {
	a := newAPIKeyApp(t)
	viewer := a.createRole("viewer", "api.content.post.list")
	create := func(token string, body map[string]any) apiKeyResponse {
		return a.send("POST", "/api/api-key", token, body)
	}
	body := func(changes ...any) map[string]any {
		b := map[string]any{"name": " CI ", "role_ids": []string{viewer.ID.String()}}
		for i := 0; i < len(changes); i += 2 {
			b[changes[i].(string)] = changes[i+1]
		}
		return b
	}

	created := create(a.root, body())
	require.Equal(t, 200, created.status, created.body)
	key := created.text("key")
	assert.Regexp(t, regexp.MustCompile(`^fsk_[a-z2-7]{12}_[A-Za-z0-9_-]{43}$`), key)
	assert.Equal(t, "no-store", created.header.Get("Cache-Control"))
	assert.Equal(t, "CI", created.text("name"))
	assert.Equal(t, key[4:16], created.text("key_id"))
	assert.Equal(t, "active", created.text("status"))
	assert.Equal(t, "viewer", created.text("roles", 0, "name"))
	assert.Equal(t, "admin", created.text("creator", "username"))
	expires := utils.Must(time.Parse(time.RFC3339, created.text("expires_at")))
	assert.WithinDuration(t, time.Now().AddDate(0, 0, 90), expires, time.Minute)

	list := a.send("GET", "/api/api-key", a.root, nil)
	require.Equal(t, 200, list.status, list.body)
	assert.InDelta(t, 1, list.get("total"), 0)
	assert.InDelta(t, 365, list.get("max_lifetime"), 0)
	assert.Equal(t, created.text("id"), list.text("items", 0, "id"))
	hash := a.storedKey(created.text("id")).GetString("key_hash")
	assert.Len(t, hash, 64)
	for _, answer := range []string{created.body, list.body} {
		assert.NotContains(t, answer, hash)
		assert.NotContains(t, answer, "hash")
	}
	assert.NotContains(t, list.body, key)
	assert.NotContains(t, a.storedKey(created.text("id")).String(), key[17:])

	in := func(days int) string { return time.Now().AddDate(0, 0, days).Format(time.RFC3339) }
	rootRole := utils.Must(db.Builder[*fs.Role](a.DB()).Where(db.EQ("root", true)).First(t.Context()))
	for name, tt := range map[string]struct {
		body   map[string]any
		status int
	}{
		"a root role":        {body("role_ids", []string{viewer.ID.String(), rootRole.ID.String()}), 422},
		"an unknown role":    {body("role_ids", []string{"01900000-0000-7000-8000-000000000000"}), 422},
		"no roles":           {body("role_ids", []string{}), 422},
		"not a role ID":      {body("role_ids", []string{"viewer"}), 400},
		"no name":            {body("name", "  "), 422},
		"a long name":        {body("name", strings.Repeat("a", 101)), 422},
		"a control char":     {body("name", "a\nb"), 422},
		"already expired":    {body("expires_at", in(-1)), 422},
		"more than one year": {body("expires_at", in(367)), 422},
		"one year":           {body("expires_at", in(365)), 200},
		"not a time":         {body("expires_at", "tomorrow"), 400},
	} {
		assert.Equal(t, tt.status, create(a.root, tt.body).status, name)
	}

	// The end of the last day is a bit more than a year.
	late := create(a.root, body("expires_at", time.Now().AddDate(0, 0, 365).Add(20*time.Hour).Format(time.RFC3339)))
	require.Equal(t, 200, late.status, late.body)
	assert.False(t, utils.Must(time.Parse(time.RFC3339, late.text("expires_at"))).After(time.Now().AddDate(0, 0, 365)))

	// The user has the permission api.api-key.*, which is not enough.
	for token, status := range map[string]int{"": 401, a.user: 403, key: 403, "fsk_wrong": 401} {
		assert.Equal(t, status, create(token, body()).status)
		assert.Equal(t, status, a.send("GET", "/api/api-key", token, nil).status)
		assert.Equal(t, status, a.send("DELETE", "/api/api-key/"+created.text("id"), token, nil).status)
	}
	editorKey, _ := a.createKey(a.editor)
	assert.Equal(t, 403, create(editorKey, body()).status)

	assert.Equal(t, 200, a.send("GET", "/api/content/post", key, nil).status)
	revoked := a.send("DELETE", "/api/api-key/"+created.text("id"), a.root, nil)
	require.Equal(t, 200, revoked.status, revoked.body)
	assert.Equal(t, "revoked", revoked.text("status"))
	assert.Equal(t, 401, a.send("GET", "/api/content/post", key, nil).status)
	again := a.send("DELETE", "/api/api-key/"+created.text("id"), a.root, nil)
	assert.Equal(t, revoked.text("revoked_at"), again.text("revoked_at"))
	assert.Equal(t, 404, a.send("DELETE", "/api/api-key/01900000-0000-7000-8000-000000000000", a.root, nil).status)
	assert.Equal(t, 400, a.send("DELETE", "/api/api-key/1", a.root, nil).status)

	page := a.send("GET", "/api/api-key?limit=1&page=2", a.root, nil)
	assert.Len(t, page.get("items"), 1)
	assert.InDelta(t, 4, page.get("last_page"), 0)
}

func TestAPIKeyAuthentication(t *testing.T) {
	const posts = "/api/content/post"
	var seen *fs.User
	a := newAPIKeyApp(t, func(app *fastschema.App, _ *fs.Config) {
		if app != nil {
			app.API().Add(fs.Get("whoami", func(c fs.Context, _ any) (bool, error) {
				seen = c.User()
				return seen != nil, nil
			}, &fs.Meta{Public: true}))
		}
	})
	key, id := a.createKey(a.editor)
	bad := key[:len(key)-4] + "AAAA"
	unknown := "fsk_aaaaaaaaaaaa_" + key[17:]
	expired, expiredID := a.createKey(a.editor)
	require.Equal(t, 200, a.send("GET", posts, expired, nil).status)
	a.setKey(expiredID, "expires_at", time.Now().Add(-time.Minute))
	revoked, revokedID := a.createKey(a.editor)
	require.Equal(t, 200, a.send("DELETE", "/api/api-key/"+revokedID, a.root, nil).status)

	for _, header := range [][]string{
		{"Authorization", "Bearer " + key},
		{"Authorization", "bearer  " + key},
		{"X-Auth-Token", key},
		{"Sec-WebSocket-Protocol", "Authorization, " + key},
		{"Authorization", "Basic dTpw", "X-Auth-Token", key},
		{"Authorization", "Bearer " + key, "X-Auth-Token", a.user},
		{"Authorization", "Bearer " + key, "Cookie", "token=" + a.root},
	} {
		seen = nil
		assert.Equal(t, 200, a.send("GET", posts, "", nil, header...).status, header)
		a.send("GET", "/api/whoami", "", nil, header...)
		require.NotNil(t, seen, header)
		assert.Equal(t, id, seen.ID.String(), "the key is used, not the user of the cookie")
		assert.False(t, seen.IsRoot())
	}

	// A bad key is refused everywhere, also where guests are welcome, and with the
	// cookie of a user. All answers are the same.
	answers := map[string]bool{}
	for name, token := range map[string]string{
		"wrong secret": bad, "unknown": unknown, "expired": expired, "revoked": revoked,
		"malformed": "fsk_", "too long": key + "A", "too short": key[:len(key)-1], "other alphabet": key[:30] + "." + key[31:],
	} {
		for _, path := range []string{posts, "/api/config/brand", "/api/auth/methods", "/api/whoami", "/unknown"} {
			for _, header := range []string{"Authorization", "X-Auth-Token", "Sec-WebSocket-Protocol"} {
				value := map[string]string{"Authorization": "Bearer ", "Sec-WebSocket-Protocol": "Authorization, "}[header] + token
				resp := a.send("GET", path, "", nil, header, value, "Cookie", "token="+a.root)
				assert.Equal(t, 401, resp.status, "%s %s %s", name, path, header)
				answers[resp.body] = true
			}
		}
	}
	assert.Len(t, answers, 1, "%v", answers)
	// The wrong scheme is a mistake, also with a key that is valid.
	for _, header := range []string{key, "Token " + key, "ApiKey  " + key, "Basic " + key, "Basic\t" + key, "Token " + bad, "Bearer Token " + key, "Bearer " + key + " x"} {
		for _, cookie := range []string{"", "token=" + a.root} {
			for _, path := range []string{posts, "/api/whoami", "/api/config/brand"} {
				resp := a.send("GET", path, "", nil, "Authorization", header, "Cookie", cookie)
				assert.Equal(t, 401, resp.status, "%s %q", path, header)
			}
		}
	}
	// Without a key, another scheme does not count.
	for _, header := range []string{"Basic dTpw", "Token abc", "Basic", "Token xfsk_a"} {
		assert.Equal(t, 200, a.send("GET", posts, "", nil, "Authorization", header, "Cookie", "token="+a.root).status, header)
		assert.Equal(t, false, a.send("GET", "/api/whoami", "", nil, "Authorization", header).data, header)
	}

	// Not from a cookie or a URL.
	for _, request := range [][]string{{posts, "Cookie", "token=" + key}, {posts + "?token=" + key + "&mine=" + key}} {
		assert.Equal(t, 401, a.send("GET", request[0], "", nil, request[1:]...).status)
		assert.Equal(t, false, a.send("GET", strings.Replace(request[0], posts, "/api/whoami", 1), "", nil, request[1:]...).data)
	}

	// An invalid access token is still a guest.
	assert.Equal(t, 200, a.send("GET", "/api/config/brand", "invalid", nil).status)

	for _, message := range a.log.Messages {
		for _, secret := range []string{key, bad, expired, revoked} {
			assert.NotContains(t, message.String(), secret[17:])
		}
	}
}

func TestAPIKeyRoles(t *testing.T) {
	const posts = "/api/content/post"
	a := newAPIKeyApp(t)
	ctx := context.Background()
	first, second := a.createRole("first", "api.content.post.list"), a.createRole("second", "api.content.post.create")
	key, id := a.createKey(first, second)
	status := func() [3]int {
		return [3]int{
			a.send("GET", posts, key, nil).status,
			a.send("POST", posts, key, map[string]any{"title": "a"}).status,
			a.send("GET", "/api/content/user", key, nil).status,
		}
	}
	assert.Equal(t, [3]int{200, 200, 403}, status())

	a.allow(first, "api.content.user.list", "allow")
	assert.Equal(t, [3]int{200, 200, 200}, status(), "a changed role counts at once")

	setRoot := func(root bool) {
		_, err := db.Update[*fs.Role](ctx, a.DB(), entity.New().Set("root", root), []*db.Predicate{db.EQ("id", first.ID)})
		require.NoError(t, err)
	}
	setRoot(true)
	assert.Equal(t, [3]int{403, 200, 403}, status(), "a role that becomes a root role does not count")
	setRoot(false)
	assert.Equal(t, [3]int{200, 200, 200}, status())

	_, err := db.Delete[*fs.Permission](ctx, a.DB(), []*db.Predicate{db.EQ("role_id", second.ID)})
	require.NoError(t, err)
	resp := a.send("DELETE", "/api/role/"+second.ID.String(), a.root, nil)
	require.Equal(t, 200, resp.status, resp.body)
	assert.Equal(t, [3]int{200, 403, 200}, status(), "a deleted role gives nothing")
	list := a.send("GET", "/api/api-key", a.root, nil)
	assert.Len(t, list.get("items", 0, "roles"), 1)
	assert.Equal(t, id, list.text("items", 0, "id"))

	// The rules of the owner find nothing, not even records without an owner.
	own := a.createRole("own")
	a.allow(own, "api.content.post.list", `let _ = $context.SetArg("filter", "{\"author\":\"" + string($context.User().ID) + "\"}"); true`)
	ownKey, _ := a.createKey(own)
	assert.Equal(t, 200, a.send("POST", posts, a.root, map[string]any{"title": "b", "author": ""}).status)
	owned := a.send("GET", posts, ownKey, nil)
	assert.InDelta(t, 0, owned.get("total"), 0, owned.body)
}

func TestAPIKeyCannotUseTheRoutesOfUsers(t *testing.T) {
	a := newAPIKeyApp(t)
	key, _ := a.createKey(a.editor)
	routes := []string{}
	var collect func(resource *fs.Resource, prefix string)
	collect = func(resource *fs.Resource, prefix string) {
		for _, r := range resource.Resources() {
			path := r.Name()
			if meta := r.Meta(); meta != nil && meta.Prefix != "" {
				path = meta.Prefix
			}
			if r.IsGroup() {
				collect(r, prefix+"/"+strings.Trim(path, "/"))
				continue
			}
			for method, path := range map[string]string{"GET": r.Meta().Get, "POST": r.Meta().Post} {
				if path != "" {
					routes = append(routes, method+" "+prefix+"/"+strings.Trim(path, "/"))
				}
			}
		}
	}
	collect(a.API().Find("api.auth"), "/api/auth")
	require.Greater(t, len(routes), 10)
	require.True(t, slices.Contains(routes, "GET /api/auth/me"), routes)
	for _, route := range routes {
		method, path, _ := strings.Cut(route, " ")
		resp := a.send(method, path, key, map[string]any{"current_password": "a", "new_password": "b", "confirm_password": "b"})
		assert.Equal(t, 403, resp.status, "%s %s", route, resp.body)
	}
}

func TestAPIKeyCannotDoWhatNeedsRoot(t *testing.T) {
	a := newAPIKeyApp(t)
	key, _ := a.createKey(a.editor)
	admin := utils.Must(db.Builder[*fs.User](a.DB()).Where(db.EQ("username", "admin")).First(t.Context()))
	user := utils.Must(db.Builder[*fs.User](a.DB()).Where(db.EQ("username", "user")).First(t.Context()))
	rootRole := utils.Must(db.Builder[*fs.Role](a.DB()).Where(db.EQ("root", true)).First(t.Context()))
	roles := []map[string]any{{"id": rootRole.ID}}
	for _, tt := range []struct {
		method, path string
		body         any
	}{
		{"PUT", "/api/content/user/" + user.ID.String(), map[string]any{"roles": roles}},
		{"PUT", "/api/content/user/" + admin.ID.String(), map[string]any{"password": "next"}},
		{"POST", "/api/content/user", map[string]any{"username": "x", "roles": roles}},
		{"GET", "/api/content/session", nil},
		{"POST", "/api/content/role", map[string]any{"name": "x", "root": true}},
		{"PUT", "/api/content/permission/" + a.editor.ID.String(), map[string]any{"value": "allow"}},
		{"POST", "/api/role", map[string]any{"name": "x", "root": true}},
		{"PUT", "/api/role/" + rootRole.ID.String(), map[string]any{"description": "x"}},
	} {
		resp := a.send(tt.method, tt.path, key, tt.body)
		assert.Equal(t, 403, resp.status, "%s %s: %s", tt.method, tt.path, resp.body)
	}
}

func TestAPIKeyFiles(t *testing.T) {
	a := newAPIKeyApp(t)
	key, id := a.createKey(a.editor)
	uploaded := a.upload("/api/file/upload", key, "notes.txt")
	require.Equal(t, 200, uploaded.status, uploaded.body)
	file := uploaded.text("success", 0, "id")
	require.NotEmpty(t, file, uploaded.body)
	creator := a.storedKey(id).Get("created_by")
	stored := utils.Must(db.Builder[*fs.File](a.DB()).Where(db.EQ("id", file)).Only(t.Context()))
	assert.Equal(t, creator, stored.OwnerID)

	assert.Equal(t, 403, a.send("DELETE", "/api/file", key, []string{file}).status)
	assert.Equal(t, 403, a.send("DELETE", "/api/content/file/"+file, key, nil).status)
	assert.Equal(t, 200, a.send("DELETE", "/api/file", a.root, []string{file}).status)

	a.setKey(id, "created_by", "01900000-0000-7000-8000-000000000000")
	refused := a.upload("/api/file/upload", key, "notes.txt")
	assert.Equal(t, 422, refused.status, refused.body)
	assert.Contains(t, refused.body, "does not exist anymore")
	assert.InDelta(t, 0, utils.Must(db.Builder[*fs.File](a.DB()).Count(t.Context())), 0)
	assert.Equal(t, 200, a.send("GET", "/api/content/post", key, nil).status, "the rest still works")
}

func TestAPIKeyAuditLog(t *testing.T) {
	a := newAPIKeyApp(t, func(_ *fastschema.App, config *fs.Config) {
		config.AuditConfig = &fs.AuditConfig{RedactFields: []string{"nothing"}}
	})
	key, id := a.createKey(a.editor)
	hash := a.storedKey(id).GetString("key_hash")
	post := a.send("POST", "/api/content/post", key, map[string]any{"title": "a"}, "Cookie", "token="+a.root)
	require.Equal(t, 200, post.status, post.body)

	entries := a.send("GET", "/api/tool/activity?actor_type=api_key", a.root, nil)
	require.InDelta(t, 1, entries.get("total"), 0, entries.body)
	assert.Equal(t, id, entries.text("items", 0, "actor_id"))
	assert.Equal(t, "api_key", entries.text("items", 0, "actor_type"))
	assert.Equal(t, "post", entries.text("items", 0, "schema_name"))

	require.Equal(t, 200, a.send("DELETE", "/api/api-key/"+id, a.root, nil).status)
	_, err := db.Builder[*entity.Entity](a.DB(), "_api_key").Where(db.EQ("id", id)).Delete(t.Context())
	require.NoError(t, err)
	log := a.send("GET", "/api/tool/activity?schema=_api_key", a.root, nil)
	require.InDelta(t, 3, log.get("total"), 0, "create, revoke and the delete of the test, not the use: %s", log.body)
	assert.Equal(t, "user", log.text("items", 2, "actor_type"))
	assert.Contains(t, log.text("items", 1, "changed_keys"), "revoked_at")

	assert.Contains(t, a.send("GET", "/api/tool/activity?schema=_api_key&action=create", a.root, nil).body, `\"key_hash\":\"[REDACTED]\"`)
	reader, _ := a.createKey(a.createRole("auditor", "api.tool.activity"))
	for name, token := range map[string]string{"root": a.root, "user": a.user, "key": reader} {
		for _, query := range []string{"limit=100", "schema=_api_key", "schema=_api_key&action=create", "schema=_api_key&action=delete"} {
			resp := a.send("GET", "/api/tool/activity?"+query, token, nil)
			require.Equal(t, 200, resp.status, "%s: %s", name, resp.body)
			assert.Contains(t, resp.body, key[4:16], "the public part")
			assert.NotContains(t, resp.body, hash)
			assert.NotContains(t, resp.body, key[17:])
		}
	}
}

func TestAPIKeysTurnedOff(t *testing.T) {
	a := newAPIKeyApp(t)
	key, id := a.createKey(a.editor)
	require.Equal(t, 200, a.send("GET", "/api/content/post", key, nil).status)
	off := newAPIKeyAppConfig(t, `{"api_key":{"disabled":true}}`)
	assert.True(t, strings.Contains(off, "disabled=true"), off)

	setAPIKeysDisabled(a.Config())
	assert.Equal(t, 401, a.send("GET", "/api/content/post", key, nil).status)
	assert.Equal(t, 401, a.send("GET", "/api/config/brand", key, nil).status)
	for method, path := range map[string]string{"GET": "/api/api-key", "POST": "/api/api-key", "DELETE": "/api/api-key/" + id} {
		assert.Equal(t, 403, a.send(method, path, a.root, map[string]any{}).status, method)
	}
	assert.Equal(t, 200, a.send("GET", "/api/content/post", a.root, nil).status)
}

func TestAPIKeyLastUse(t *testing.T) {
	a := newAPIKeyApp(t)
	key, id := a.createKey(a.editor)
	assert.Nil(t, a.storedKey(id).Get("last_used_at"))
	use := func() {
		req := httptest.NewRequest("GET", "/api/content/post", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		require.Equal(t, 200, a.do(req).status)
	}
	use()
	require.Eventually(t, func() bool { return a.storedKey(id).Get("last_used_at") != nil }, 5*time.Second, 20*time.Millisecond)
	used := a.storedKey(id)
	assert.WithinDuration(t, time.Now(), used.Get("last_used_at").(time.Time), time.Minute)
	assert.Equal(t, "0.0.0.0", used.GetString("last_used_ip"))

	// Not every request writes.
	before := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	a.setKey(id, "last_used_at", before)
	for range 5 {
		use()
	}
	time.Sleep(200 * time.Millisecond)
	assert.WithinDuration(t, before, a.storedKey(id).Get("last_used_at").(time.Time), 0)

	a.setKey(id, "last_used_at", time.Now().Add(-time.Hour))
	use()
	assert.Eventually(t, func() bool {
		return time.Since(a.storedKey(id).Get("last_used_at").(time.Time)) < time.Minute
	}, 5*time.Second, 20*time.Millisecond)
}

// The database must stay open until the last use is written.
func TestAPIKeyLastUseBeforeShutdown(t *testing.T) {
	var database string
	a := newAPIKeyApp(t, func(app *fastschema.App, config *fs.Config) {
		if app == nil {
			database = filepath.Join(config.Dir, "test.db")
			config.DBConfig = &db.Config{Driver: "sqlite", Name: database}
			return
		}
		app.OnPreDBExec(func(_ context.Context, option *db.QueryOption) error {
			if strings.Contains(option.Query, "last_used_ip") {
				time.Sleep(300 * time.Millisecond)
			}
			return nil
		})
	})
	key, _ := a.createKey(a.editor)
	require.Equal(t, 200, a.send("GET", "/api/content/post", key, nil).status)
	require.NoError(t, a.Shutdown())

	client := utils.Must(entdbadapter.NewEntClient(
		&db.Config{Driver: "sqlite", Name: database, MigrationMode: "manual", Logger: a.log}, a.SchemaBuilder(),
	))
	defer func() { require.NoError(t, client.Close()) }()
	rows, err := client.Query(t.Context(), "SELECT last_used_ip FROM _api_keys")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "0.0.0.0", rows[0].Get("last_used_ip"))
}

// Random keys must not reach the database one by one.
func TestAPIKeyFlood(t *testing.T) {
	a := newAPIKeyApp(t)
	key, _ := a.createKey(a.editor)
	require.Equal(t, 200, a.send("GET", "/api/content/post", key, nil).status)
	queries := 0
	a.OnPreDBQuery(func(_ context.Context, option *db.QueryOption) error {
		if option.Schema != nil && option.Schema.Name == "_api_key" {
			queries++
		}
		return nil
	})
	const alphabet = "abcdefghijklmnopqrstuvwxyz234567"
	start := time.Now()
	for i := range 300 {
		id := strings.Repeat("b", 10) + string(alphabet[i%32]) + string(alphabet[i/32])
		assert.Equal(t, 401, a.send("GET", "/api/config/brand", "fsk_"+id+key[16:], nil).status)
	}
	assert.LessOrEqual(t, queries, int(time.Since(start)/time.Second)+2)
	assert.Equal(t, 200, a.send("GET", "/api/content/post", key, nil).status)

	fresh, _ := a.createKey(a.editor)
	assert.Equal(t, 200, a.send("GET", "/api/content/post", fresh, nil).status, "a new key works at once")
}
