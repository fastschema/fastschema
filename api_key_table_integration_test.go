package fastschema_test

import (
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Until the migration is applied, the answer says what is missing.
func TestAPIKeysWithoutTable(t *testing.T) {
	// Each request with a key reads it from the database.
	a := newAPIKeyApp(t, func(_ *fastschema.App, config *fs.Config) {
		if config.AuthConfig == nil {
			config.AuthConfig = &fs.AuthConfig{}
		}
		config.AuthConfig.TokenCheckCache = -1
	})
	key, id := a.createKey(a.editor)
	require.Equal(t, 200, a.send("GET", "/api/content/post", key, nil).status)
	rename := func(from, to string) {
		_, err := a.DB().Exec(t.Context(), "ALTER TABLE "+from+" RENAME TO "+to)
		require.NoError(t, err)
	}
	rename("_api_keys", "moved")

	body := map[string]any{"name": "new", "role_ids": []string{a.editor.ID.String()}}
	routes := [][2]string{{"GET", "/api/api-key"}, {"POST", "/api/api-key"}, {"DELETE", "/api/api-key/" + id}}
	for _, route := range routes {
		resp := a.send(route[0], route[1], a.root, body)
		assert.Equal(t, 503, resp.status, "%v: %s", route, resp.body)
		assert.Contains(t, resp.body, "migration", "%v", route)
		assert.NotContains(t, resp.body, "no such table")
		assert.Equal(t, 403, a.send(route[0], route[1], a.user, body).status, route)
		assert.Equal(t, 401, a.send(route[0], route[1], "", body).status, route)
	}
	assert.Equal(t, 400, a.send("DELETE", "/api/api-key/1", a.root, nil).status)

	// A key gives no access, also not that of a guest, and the answer says nothing. The
	// keys are not loaded for each unknown one, so it can also be refused without that.
	for token, statuses := range map[string][]int{
		key: {500},
		"fsk_aaaaaaaaaaaa_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA": {500, 401},
	} {
		for _, path := range []string{"/api/content/post", "/api/config/brand", "/api/api-key"} {
			resp := a.send("GET", path, token, nil)
			assert.Contains(t, statuses, resp.status, path)
			assert.NotContains(t, resp.body, "migration")
		}
	}

	// The app does not have to start again.
	rename("moved", "_api_keys")
	assert.Equal(t, 200, a.send("GET", "/api/api-key", a.root, nil).status)
	assert.Equal(t, 200, a.send("GET", "/api/content/post", key, nil).status)
	assert.Equal(t, 404, a.send("DELETE", "/api/api-key/"+uuid.NewString(), a.root, nil).status)

	// Another error of the database is not about the migration.
	_, err := a.DB().Exec(t.Context(), "ALTER TABLE _api_keys RENAME COLUMN id TO moved")
	require.NoError(t, err)
	for _, route := range routes {
		resp := a.send(route[0], route[1], a.root, body)
		assert.Equal(t, 500, resp.status, "%v: %s", route, resp.body)
		assert.NotContains(t, resp.body, "no such column")
	}
}
