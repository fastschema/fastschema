package fastschema_test

import (
	"context"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withGetter replaces the getter of the hidden field.
func withGetter(t *testing.T, getter string) func(config *fs.Config) {
	return func(config *fs.Config) {
		file := strings.Replace(articleSchema, `"getter": "$undefined"`, `"getter": "`+getter+`"`, 1)
		require.NoError(t, utils.WriteFile(config.Dir+"/data/schemas/article.json", file))
	}
}

// A getter that asks for the user gets the answer of a request without one.
func TestWebhookGetterAsksForUser(t *testing.T) {
	a := newWebhookApp(t, withGetter(t, "$context.User() != nil && $context.User().IsRoot() ? $args.Value : $undefined"))
	a.createWebhook("article")
	path := "/api/content/article/" + a.createArticle("one")
	assert.Equal(t, "hidden-value", a.ok("GET", path, nil).get("hidden"))
	a.ok("PUT", path, map[string]any{"title": "two"})
	a.ok("DELETE", path, nil)
	deliveries := a.deliveries()
	require.Len(t, deliveries, 3)
	for _, delivery := range deliveries {
		assert.NotContains(t, delivery.Payload, "hidden")
		assert.NotContains(t, delivery.Payload, "truncated", "the getter must not fail")
		assert.Contains(t, delivery.Payload, `"title":"`)
	}
}

// Every update has the list of the changed fields, also an empty one.
func TestWebhookUpdateWithoutVisibleChange(t *testing.T) {
	a := newWebhookApp(t)
	a.createWebhook("article")
	path := "/api/content/article/" + a.createArticle("one")
	a.ok("PUT", path, map[string]any{"hidden": "other"})
	a.ok("PUT", path, map[string]any{"title": "one"})
	a.ok("DELETE", path, nil)
	for _, delivery := range a.deliveries() {
		if delivery.Event == "content.update" {
			assert.Contains(t, delivery.Payload, `"changed":[]`)
		} else {
			assert.NotContains(t, delivery.Payload, `"changed"`)
		}
	}
	assert.Len(t, a.deliveries(), 4)
}

// The hooks of the app can use the transaction while the records are read, as in the
// other hooks of a mutation. They see no user.
func TestWebhookQueryHooksHaveTransaction(t *testing.T) {
	var reads, inTx, withUser int
	var recording bool
	hooks := &fs.Hooks{DBHooks: &db.Hooks{}}
	hooks.DBHooks.PostDBQuery = append(hooks.DBHooks.PostDBQuery,
		func(ctx context.Context, option *db.QueryOption, entities []*entity.Entity) ([]*entity.Entity, error) {
			if !recording || option.Schema == nil || option.Schema.Name != "article" {
				return entities, nil
			}
			reads++
			if ctx.Value("user") != nil {
				withUser++
			}
			if tx := db.TxFromContext(ctx); tx != nil {
				inTx++
				// The record exists only in the transaction.
				rows, err := tx.Query(ctx, "SELECT id FROM articles")
				if err != nil || len(rows) != 1 {
					inTx = -1000
				}
			}
			return entities, nil
		})
	a := newWebhookApp(t, func(config *fs.Config) { config.Hooks = hooks })
	a.createWebhook("article")
	recording = true
	a.createArticle("one")
	recording = false
	assert.Equal(t, 1, reads)
	assert.Equal(t, 1, inTx)
	assert.Zero(t, withUser)
	assert.Len(t, a.deliveries(), 1)
}

// The check of the sums and the message are in the same transaction, and a refused
// update has no message.
func TestWebhookUpdateOfFieldWithRules(t *testing.T) {
	a := newWebhookApp(t, func(config *fs.Config) {
		file := strings.Replace(articleSchema, `"fields": [`,
			`"fields": [{"type": "int", "name": "stock", "label": "Stock", "optional": true, "validation": {"min": 0}},`, 1)
		require.NoError(t, utils.WriteFile(config.Dir+"/data/schemas/article.json", file))
	})
	a.createWebhook("article")
	id := a.ok("POST", "/api/content/article", map[string]any{"title": "one", "stock": 5}).text("id")
	path := "/api/content/article/" + id

	resp := a.send("PUT", path, a.root, map[string]any{"$add": map[string]any{"stock": -6}})
	assert.Equal(t, 422, resp.status, resp.body)
	assert.Len(t, a.deliveries(), 1, "only the create")

	a.ok("PUT", path, map[string]any{"$add": map[string]any{"stock": -2}})
	var updates []string
	for _, delivery := range a.deliveries() {
		if delivery.Event == "content.update" {
			updates = append(updates, delivery.Payload)
		}
	}
	require.Len(t, updates, 1)
	assert.Contains(t, updates[0], `"stock":3`)
	assert.Contains(t, updates[0], `"changed":["stock"]`)
}

// Whoever runs the receiver must not get a link that opens the file.
func TestWebhookPrivateFileHasNoLink(t *testing.T) {
	a := newWebhookApp(t, func(config *fs.Config) {
		config.StorageConfig = &fs.StorageConfig{DefaultDisk: "public", Disks: []*fs.DiskConfig{
			{Name: "public", Driver: "local", Root: "public", PublicPath: "/files"},
			{Name: "documents", Driver: "local", Root: "documents", Private: true},
		}}
	})
	a.createWebhook("file")
	resp := a.upload("/api/file/upload?disk=documents", "notes.txt", "Some notes")
	require.Equal(t, 200, resp.status, resp.body)
	assert.Contains(t, resp.body, "signature=")

	deliveries := a.deliveries()
	require.Len(t, deliveries, 1)
	assert.Contains(t, deliveries[0].Payload, "notes.txt")
	assert.NotContains(t, deliveries[0].Payload, "signature")
	assert.NotContains(t, deliveries[0].Payload, "/file/content/")
}
