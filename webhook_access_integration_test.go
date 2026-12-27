package fastschema_test

import (
	"context"
	"encoding/base64"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func webhookRoutes(webhookID, deliveryID string) [][2]string {
	return [][2]string{
		{"GET", "/api/webhook"},
		{"POST", "/api/webhook"},
		{"PUT", "/api/webhook/" + webhookID},
		{"DELETE", "/api/webhook/" + webhookID},
		{"POST", "/api/webhook/" + webhookID + "/rotate"},
		{"POST", "/api/webhook/" + webhookID + "/test"},
		{"GET", "/api/webhook/delivery"},
		{"GET", "/api/webhook/delivery/" + deliveryID},
		{"POST", "/api/webhook/delivery/" + deliveryID + "/resend"},
	}
}

func TestWebhooksAreOnlyForRootUsers(t *testing.T) {
	a := newWebhookApp(t)
	webhookID, secret := a.createWebhook("article")
	a.createArticle("one")
	delivery := a.deliveries()[0].ID.String()
	for _, route := range webhookRoutes(webhookID, delivery) {
		body := map[string]any{"name": "x", "active": false}
		assert.Equal(t, 403, a.send(route[0], route[1], a.user, body).status, "%v", route)
		assert.Equal(t, 401, a.send(route[0], route[1], "", body).status, "%v", route)
	}
	assert.Equal(t, true, a.ok("GET", "/api/webhook", nil).get("items", 0, "active"))
	assert.Empty(t, a.target.all())
	assert.NotEmpty(t, secret)
}

func TestWebhooksAreOffByDefault(t *testing.T) {
	a := newWebhookApp(t, func(config *fs.Config) { config.WebhookConfig = nil }).start()
	id := "01a2b661-94d3-7009-a954-7bcac2318f2b"
	for _, route := range webhookRoutes(id, id) {
		resp := a.send(route[0], route[1], a.root, map[string]any{})
		assert.Equal(t, 403, resp.status, "%v", route)
		assert.Contains(t, resp.body, "WEBHOOK_ENABLED=true")
	}
	assert.Empty(t, a.Hooks().DBHooks.Recorders)
}

func TestConfigTellsRootUsersThatWebhooksAreOn(t *testing.T) {
	a := newWebhookApp(t)
	assert.Equal(t, true, a.ok("GET", "/api/config", nil).get("webhooks"))
	resp := a.send("GET", "/api/config", a.user, nil)
	assert.Equal(t, 200, resp.status)
	assert.NotContains(t, resp.body, `"webhooks"`)

	a = newWebhookApp(t, func(config *fs.Config) { config.WebhookConfig = nil }).start()
	assert.NotContains(t, a.ok("GET", "/api/config", nil).body, `"webhooks"`)
}

func TestWebhookInput(t *testing.T) {
	a := newWebhookApp(t)
	input := func(key string, value any) map[string]any {
		body := map[string]any{
			"name": "hook", "url": "https://example.com/", "schemas": []string{"article"}, "events": allEvents,
		}
		if value == nil {
			delete(body, key)
		} else {
			body[key] = value
		}
		return body
	}
	for _, tt := range []struct {
		key   string
		value any
	}{
		{"name", nil}, {"name", " "}, {"name", "a\nb"}, {"name", strings.Repeat("a", 101)},
		{"url", nil}, {"url", ""}, {"url", "ftp://example.com/"}, {"url", "https://user:pass@example.com/"},
		{"url", "http://10.0.0.1/"}, {"url", "http://[::1]/"}, {"url", "http://169.254.169.254/latest"},
		{"url", "https://example.com/" + strings.Repeat("a", 2000)},
		{"schemas", nil}, {"schemas", []string{}}, {"schemas", []string{"unknown"}}, {"schemas", []string{"role"}},
		{"schemas", []string{"session"}}, {"schemas", []string{"permission"}}, {"schemas", []string{"_activity"}},
		{"schemas", []string{"_webhook"}}, {"events", nil}, {"events", []string{}}, {"events", []string{"webhook.test"}},
	} {
		resp := a.send("POST", "/api/webhook", a.root, input(tt.key, tt.value))
		assert.Equal(t, 422, resp.status, "%s=%v: %s", tt.key, tt.value, resp.body)
	}
	assert.Equal(t, 422, a.send("POST", "/api/webhook", a.root, map[string]any{}).status)

	created := a.ok("POST", "/api/webhook", input("active", false))
	assert.Equal(t, false, created.get("active"))
	path := "/api/webhook/" + created.text("id")
	assert.Equal(t, 422, a.send("PUT", path, a.root, map[string]any{"url": "http://127.0.0.2/"}).status)
	updated := a.ok("PUT", path, map[string]any{"name": "new", "schemas": []string{"*"}})
	assert.Equal(t, "new", updated.text("name"))
	assert.Equal(t, "https://example.com/", updated.text("url"))
	assert.Equal(t, 404, a.send("PUT", "/api/webhook/01a2b661-94d3-7009-a954-7bcac2318f2b", a.root, map[string]any{}).status)
	assert.Equal(t, 400, a.send("PUT", "/api/webhook/x", a.root, map[string]any{}).status)

	// A schema that was deleted does not prevent other changes.
	other := strings.ReplaceAll(articleSchema, "article", "other")
	a.ok("POST", "/api/schema", utils.Must(utils.ParseHJSON[map[string]any]([]byte(other))))
	a.ok("PUT", path, map[string]any{"schemas": []string{"other"}})
	a.ok("DELETE", "/api/schema/other", nil)
	a.ok("PUT", path, map[string]any{"schemas": []string{"other", "article"}})
}

func TestWebhookSecrets(t *testing.T) {
	a := newWebhookApp(t, func(config *fs.Config) {
		config.AuditConfig = &fs.AuditConfig{RedactFields: []string{"nothing"}}
		config.DBConfig = &db.Config{
			Driver: "sqlite", Name: filepath.Join(config.Dir, "test.db"), LogQueries: true, Logger: config.Logger,
		}
	}).start()
	created := a.ok("POST", "/api/webhook", map[string]any{
		"name": "hook", "url": a.target.URL + "/url-token", "schemas": []string{"article"}, "events": allEvents,
	})
	id, first := created.text("id"), created.text("secret")
	assert.Equal(t, "no-store", created.header.Get("Cache-Control"))
	require.True(t, strings.HasPrefix(first, "whsec_"), first)

	stored := func() []*fs.Webhook {
		ctx := context.WithValue(context.Background(), fs.WebhookSecretKey, "true") //nolint:staticcheck
		return utils.Must(db.Builder[*fs.Webhook](a.DB()).Get(ctx))
	}
	encrypted := []string{stored()[0].Secret}
	rotated := a.ok("POST", "/api/webhook/"+id+"/rotate", nil)
	second := rotated.text("secret")
	assert.NotEqual(t, first, second)
	assert.NotNil(t, rotated.get("previous_secret_until"))
	encrypted = append(encrypted, stored()[0].Secret)

	// Both secrets are valid now.
	a.createArticle("one")
	request := a.target.wait(t, 1)[0]
	verify(t, request, first)
	verify(t, request, second)

	answers := []string{
		a.ok("GET", "/api/webhook", nil).body, a.ok("PUT", "/api/webhook/"+id, map[string]any{"name": "new"}).body,
		a.ok("POST", "/api/webhook/"+id+"/test", nil).body, a.ok("GET", "/api/webhook/delivery", nil).body,
		a.ok("GET", "/api/config", nil).body, a.ok("DELETE", "/api/webhook/"+id, nil).body,
	}
	activity := a.ok("GET", "/api/tool/activity?limit=100", nil).body
	for _, action := range []string{"create", "update", "delete"} {
		count, err := db.Builder[*fs.Activity](a.DB()).
			Where(db.EQ("schema_name", "_webhook"), db.EQ("action", action)).Count(context.Background())
		require.NoError(t, err)
		assert.NotZero(t, count, action)
	}
	assert.Contains(t, activity, a.target.URL+"/[REDACTED]")
	assert.NotContains(t, activity, "url-token")
	log, logged := strings.Builder{}, false
	for _, message := range a.log.Messages {
		log.WriteString(message.String())
		logged = logged || strings.Contains(message.String(), "INSERT INTO `_webhooks`")
	}
	assert.True(t, logged, "the queries must be in the log")
	database := utils.Must(os.ReadFile(filepath.Join(a.Config().Dir, "test.db")))
	wal, _ := os.ReadFile(filepath.Join(a.Config().Dir, "test.db-wal"))
	for _, secret := range []string{first, second} {
		key := strings.TrimPrefix(secret, "whsec_")
		raw := string(utils.Must(base64.StdEncoding.DecodeString(key)))
		for name, text := range map[string]string{
			"answers": strings.Join(answers, ""), "activity": activity, "log": log.String(),
			"database": string(database) + string(wal),
		} {
			assert.False(t, strings.Contains(text, key) || strings.Contains(text, raw), name)
		}
	}
	for _, secret := range encrypted {
		assert.NotContains(t, strings.Join(answers, ""), secret)
		assert.NotContains(t, activity, secret)
		assert.NotContains(t, log.String(), secret)
	}
}

func TestWebhookNeedsAppKey(t *testing.T) {
	a := newWebhookApp(t, func(config *fs.Config) { config.AppKey = "too short" })
	resp := a.send("POST", "/api/webhook", a.root, map[string]any{
		"name": "hook", "url": "https://example.com/", "schemas": []string{"*"}, "events": allEvents,
	})
	assert.Equal(t, 422, resp.status)
	assert.Contains(t, resp.body, "APP_KEY must have 16, 24 or 32 characters")
}

// The schemas do not exist for the API, not even for a root user.
func TestWebhookSchemasAreHidden(t *testing.T) {
	a := newWebhookApp(t)
	webhookID, _ := a.createWebhook("article")
	a.createArticle("one")
	delivery := a.deliveries()[0].ID.String()
	schemaWith := func(name, namespace, target string) map[string]any {
		return map[string]any{
			"name": name, "namespace": namespace, "label_field": "title", "fields": []map[string]any{
				{"type": "string", "name": "title", "label": "Title"},
				{"type": "relation", "name": "hooks", "label": "Hooks", "optional": true, "relation": map[string]any{
					"schema": target, "field": "notes", "type": "m2m", "owner": true,
				}},
			},
		}
	}
	article := utils.Must(utils.ParseHJSON[map[string]any]([]byte(articleSchema)))
	renamed := func(from, to string) map[string]any {
		return map[string]any{"schema": article, "rename_fields": []any{}, "rename_tables": []any{
			map[string]any{"type": "table", "from": from, "to": to},
		}}
	}
	type request struct {
		method, path string
		body         any
	}
	// The table of a many-to-many relation can also be the name of a schema.
	withJunction := func(names map[string]any) map[string]any {
		note := schemaWith("note", "notes", "article")
		relation := note["fields"].([]map[string]any)[1]["relation"].(map[string]any)
		maps.Copy(relation, names)
		return note
	}
	requests := []request{
		{"POST", "/api/schema", withJunction(map[string]any{"junction_table": "_webhook"})},
		{"POST", "/api/schema", withJunction(map[string]any{"junction_table": "_Webhook_Delivery"})},
		{"POST", "/api/schema", withJunction(map[string]any{"junction_table": "_webhook_deliveries"})},
		{"POST", "/api/schema", withJunction(map[string]any{"source_column": "_webhook", "target_column": "delivery"})},
		{"POST", "/api/schema", schemaWith("note", "_WEBHOOKS", "article")},
		{"PUT", "/api/schema/article", renamed("_webhook_deliveries", "stolen")},
		{"PUT", "/api/schema/article", renamed("articles", "_webhooks")},
	}
	for name, id := range map[string]string{"_webhook": webhookID, "_webhook_delivery": delivery} {
		requests = append(requests, []request{
			{"GET", "/api/content/" + name, nil},
			{"GET", "/api/content/" + name + `?select=secret&filter={"secret":{"$like":"a%"}}&sort=secret`, nil},
			{"GET", "/api/content/" + name + "/" + id, nil},
			{"POST", "/api/content/" + name, map[string]any{"name": "x"}},
			{"PUT", "/api/content/" + name + "/" + id, map[string]any{"active": false}},
			{"PUT", "/api/content/" + name + "/update?filter={}", map[string]any{"active": false}},
			{"DELETE", "/api/content/" + name + "/" + id, nil},
			{"DELETE", "/api/content/" + name + "/delete?filter={}", nil},
			{"GET", "/api/schema/" + name, nil},
			{"PUT", "/api/schema/" + name, map[string]any{"schema": article}},
			{"DELETE", "/api/schema/" + name, nil},
			{"POST", "/api/schema", schemaWith(name, "others", "article")},
			{"POST", "/api/schema", schemaWith("note", "notes", name)},
			{"POST", "/api/schema/export", map[string]any{"schemas": []string{name}}},
		}...)
		content := strings.ReplaceAll(articleSchema, "article", name)
		assert.Equal(t, 400, a.upload("/api/schema/import", name+".json", content).status)
	}
	for _, r := range requests {
		for user, token := range map[string]string{"root": a.root, "user": a.user} {
			resp := a.send(r.method, r.path, token, r.body)
			assert.Contains(t, []int{400, 403, 404, 422}, resp.status, "%s %s %s: %s", user, r.method, r.path, resp.body)
		}
	}
	files := utils.Must(filepath.Glob(filepath.Join(a.Config().Dir, "data", "schemas", "*.json")))
	assert.Len(t, files, 1, "%v", files)
	assert.Equal(t, true, a.ok("GET", "/api/webhook", nil).get("items", 0, "active"))
	assert.Len(t, a.deliveries(), 1)

	for _, path := range []string{"/api/schema", "/api/config", "/api/tool/stats"} {
		// Only the config of a root user names them, to say that they are on.
		body := strings.Replace(a.ok("GET", path, nil).body, `"webhooks":true`, "", 1)
		assert.NotContains(t, body, "webhook", path)
	}
	spec := string(utils.Must(a.CreateOpenAPISpec()))
	assert.NotContains(t, spec, "_webhook")
	assert.NotContains(t, spec, "previous_secret\"")
	assert.Contains(t, spec, "/api/webhook/{id}/rotate")
}

func TestWebhookSchemasCannotBeChangedByFiles(t *testing.T) {
	for name, content := range map[string]string{
		"table":    `{"name": "note", "namespace": "_webhook_deliveries", "label_field": "title", "fields": [{"type": "string", "name": "title", "label": "Title"}]}`,
		"_webhook": `{"name": "_webhook", "namespace": "other", "label_field": "name", "fields": []}`,
		// An app that already had its own schema with this name.
		"own fields": `{"name": "_webhook", "namespace": "_webhooks", "label_field": "title", "fields": [{"type": "string", "name": "title", "label": "Title"}]}`,
	} {
		clearEnvs(t)
		dir := tempDir(t)
		require.NoError(t, utils.MkDirs(dir+"/data/schemas"))
		require.NoError(t, os.WriteFile(dir+"/data/schemas/"+name+".json", []byte(content), 0o600))
		_, err := fastschema.New(&fs.Config{HideResourcesInfo: true, Dir: dir})
		assert.ErrorContains(t, err, "_webhook", name)
	}
}

// A webhook for users has what the content API gives a root user.
func TestWebhookUserPayload(t *testing.T) {
	a := newWebhookApp(t).start()
	a.createWebhook("*")
	created := a.ok("POST", "/api/content/user", map[string]any{
		"username": "new", "email": "new@site.local", "provider": "local", "password": "first-password", "active": true,
	})
	path := "/api/content/user/" + created.text("id")
	a.ok("PUT", path, map[string]any{"password": "second-password", "email": "other@site.local"})
	detail := a.ok("GET", path, nil).data
	a.ok("DELETE", path, nil)
	_, err := db.Create[*fs.Role](t.Context(), a.DB(), entity.New().Set("name", "no event"))
	require.NoError(t, err)
	a.login("user", "user-password") // creates a session

	requests := a.target.wait(t, 3)
	for _, request := range requests {
		assert.Equal(t, "user", request.data["schema"])
		assert.NotContains(t, request.body, "password")
		assert.NotContains(t, request.body, "argon2")
		if request.data["type"] == "content.update" {
			assert.Contains(t, request.data["changed"], "email")
			assert.Equal(t, detail, request.data["data"], "the same as in the content API")
		}
	}
	for _, delivery := range a.deliveries() {
		assert.Equal(t, "user", delivery.SchemaName)
	}
}

// A getter must not decide by the user of the request what a receiver gets.
func TestWebhookGettersHaveNoUser(t *testing.T) {
	a := newWebhookApp(t, func(config *fs.Config) {
		getter := `"name": "hidden", "label": "Hidden", "optional": true, "getter": "$context.Value('user') != nil ? 'for users' : $undefined"`
		file := strings.Replace(articleSchema, `"name": "hidden", "label": "Hidden", "optional": true, "getter": "$undefined"`, getter, 1)
		require.NoError(t, utils.WriteFile(config.Dir+"/data/schemas/article.json", file))
	}).start()
	a.createWebhook("article")
	path := "/api/content/article/" + a.createArticle("one")
	assert.Equal(t, "for users", a.ok("GET", path, nil).get("hidden"))
	a.ok("PUT", path, map[string]any{"title": "two"})
	a.ok("DELETE", path, nil)
	for _, request := range a.target.wait(t, 3) {
		assert.NotContains(t, request.body, "for users")
	}
}

// A payload has no password even if a changed schema shows it.
func TestWebhookPasswordWithoutGetter(t *testing.T) {
	a := newWebhookApp(t)
	user, err := a.DB().SchemaBuilder().Schema("user")
	require.NoError(t, err)
	password := user.Field("password")
	password.Getter = "$args.Value"
	require.NoError(t, password.Init())
	a.start().createWebhook("user")
	id := a.ok("POST", "/api/content/user", map[string]any{
		"username": "new", "email": "new@site.local", "provider": "local", "password": "first-password", "active": true,
	}).text("id")
	a.ok("DELETE", "/api/content/user/"+id, nil)
	for _, request := range a.target.wait(t, 2) {
		assert.Contains(t, request.body, "new@site.local")
		assert.NotContains(t, request.body, "password")
	}
}

func TestWebhookErrorsHaveNoAddress(t *testing.T) {
	a := newWebhookApp(t, func(config *fs.Config) { config.OutboundConfig = nil })
	resp := a.ok("POST", "/api/webhook", map[string]any{
		"name": "hook", "url": "http://localhost:1/token", "schemas": []string{"article"}, "events": allEvents,
	})
	test := a.ok("POST", "/api/webhook/"+resp.text("id")+"/test", nil)
	assert.Equal(t, "failed", test.text("status"))
	assert.Equal(t, "request to localhost failed: the address of the host is not allowed", test.text("error"))
	assert.NotContains(t, test.body, "127.0.0.1")
	assert.NotContains(t, test.body, "::1")
	assert.Equal(t, http.StatusOK, test.status)
}

// Until the migration is applied, the answer says what is missing.
func TestWebhookWithoutTables(t *testing.T) {
	for _, table := range []string{"_webhooks", "_webhook_deliveries"} {
		a := newWebhookApp(t)
		webhookID, _ := a.createWebhook("article")
		a.createArticle("one")
		delivery := a.deliveries()[0].ID.String()
		_, err := a.DB().Exec(t.Context(), "ALTER TABLE "+table+" RENAME TO moved")
		require.NoError(t, err)
		unavailable := 0
		for _, route := range webhookRoutes(webhookID, delivery) {
			body := map[string]any{
				"name": "hook", "url": "https://example.com/", "schemas": []string{"*"}, "events": allEvents,
			}
			resp := a.send(route[0], route[1], a.root, body)
			if resp.status == 200 {
				continue // needs only the other table
			}
			unavailable++
			assert.Equal(t, 503, resp.status, "%s %v: %s", table, route, resp.body)
			assert.Contains(t, resp.body, "migration", "%v", route)
			assert.NotContains(t, resp.body, "no such table")
			assert.Equal(t, 403, a.send(route[0], route[1], a.user, body).status)
		}
		assert.GreaterOrEqual(t, unavailable, 5, table)
	}
}

// Of two rotations at the same time, only one answers with a secret that is stored.
func TestWebhookRotationsAtTheSameTime(t *testing.T) {
	other := func(context.Context) {}
	hooks := &fs.Hooks{DBHooks: &db.Hooks{}}
	hooks.DBHooks.PreDBUpdate = append(hooks.DBHooks.PreDBUpdate,
		func(ctx context.Context, s *schema.Schema, _ *[]*db.Predicate, _ *entity.Entity) error {
			if s.Name == fs.WebhookSchema {
				other(ctx)
			}
			return nil
		})
	a := newWebhookApp(t, func(config *fs.Config) { config.Hooks = hooks })
	id, _ := a.createWebhook("article")
	other = func(ctx context.Context) {
		_, err := a.DB().Exec(ctx, "UPDATE _webhooks SET secret = 'of the other one'")
		require.NoError(t, err)
	}
	resp := a.send("POST", "/api/webhook/"+id+"/rotate", a.root, nil)
	assert.Equal(t, 422, resp.status, resp.body)
	assert.NotContains(t, resp.body, "whsec_")
	rows, err := a.DB().Query(t.Context(), "SELECT secret FROM _webhooks")
	require.NoError(t, err)
	assert.Equal(t, "of the other one", rows[0].Get("secret"))
}
