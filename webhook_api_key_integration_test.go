package fastschema_test

import (
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A key is for the content. It must not send the content to another server, whatever its
// roles permit.
func TestWebhooksAndAPIKeys(t *testing.T) {
	a := newWebhookApp(t)
	webhookID, _ := a.createWebhook("article")
	role, err := db.Builder[*fs.Role](a.DB()).Where(db.EQ("name", "editor")).First(t.Context())
	require.NoError(t, err)
	key := a.ok("POST", "/api/api-key", map[string]any{"name": "key", "role_ids": []string{role.ID.String()}}).text("key")
	require.NotEmpty(t, key)

	created := a.send("POST", "/api/content/article", key, map[string]any{"title": "by a key"})
	require.Equal(t, 200, created.status, created.body)
	path := "/api/content/article/" + created.text("id")
	require.Equal(t, 200, a.send("PUT", path, key, map[string]any{"title": "changed"}).status)
	require.Equal(t, 200, a.send("DELETE", path, key, nil).status)
	deliveries := a.deliveries()
	require.Len(t, deliveries, 3)
	for i, event := range allEvents {
		assert.Equal(t, event, deliveries[i].Event)
		assert.Equal(t, created.text("id"), deliveries[i].RecordID)
		assert.NotContains(t, deliveries[i].Payload, key)
	}

	routes := webhookRoutes(webhookID, deliveries[0].ID.String())
	refused := func(name string) {
		for _, route := range routes {
			resp := a.send(route[0], route[1], key, map[string]any{"name": "x", "active": false})
			assert.Contains(t, []int{401, 403}, resp.status, "%s %v: %s", name, route, resp.body)
		}
	}
	refused("every permission")
	_, err = db.Update[*fs.Role](t.Context(), a.DB(), entity.New().Set("root", true), []*db.Predicate{db.EQ("id", role.ID)})
	require.NoError(t, err)
	refused("root role")
	assert.Equal(t, true, a.ok("GET", "/api/webhook", nil).get("items", 0, "active"))
}
