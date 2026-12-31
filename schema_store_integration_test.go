package fastschema_test

import (
	"os"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func inDatabase(config *fs.Config) { config.SchemaConfig = &fs.SchemaConfig{Store: "database"} }

// The table has all schemas, also the ones that a user cannot read.
func TestSchemaVersionsAreHidden(t *testing.T) {
	for _, store := range []string{"files", "database"} {
		t.Run(store, func(t *testing.T) {
			a := newWebhookApp(t, func(config *fs.Config) { config.SchemaConfig = &fs.SchemaConfig{Store: store} }).start()
			assert.Equal(t, 422, a.send("POST", "/api/webhook", a.root, map[string]any{
				"name": "spy", "url": a.target.URL, "schemas": []string{"_schema_version"}, "events": []string{"create"},
			}).status)
			a.createWebhook("*")
			for _, request := range []struct {
				method, path string
				body         any
			}{
				{"GET", "/api/content/_schema_version", nil},
				{"GET", "/api/content/_schema_version/1", nil},
				{"POST", "/api/content/_schema_version", map[string]any{"version": 9}},
				{"PUT", "/api/content/_schema_version/1", map[string]any{"schemas": "{}"}},
				{"DELETE", "/api/content/_schema_version/1", nil},
				{"GET", "/api/schema/_schema_version", nil},
				{"DELETE", "/api/schema/_schema_version", nil},
				{"POST", "/api/schema", map[string]any{"name": "spy", "namespace": "_schema_versions", "label_field": "title", "fields": []map[string]any{
					{"type": "string", "name": "title", "label": "Title"},
				}}},
				{"POST", "/api/schema", map[string]any{"name": "spy", "namespace": "spies", "label_field": "title", "fields": []map[string]any{
					{"type": "string", "name": "title", "label": "Title"},
					{"type": "relation", "name": "versions", "label": "Versions", "optional": true, "relation": map[string]any{
						"schema": "_schema_version", "field": "spies", "type": "m2m", "owner": true,
					}},
				}}},
			} {
				status := a.send(request.method, request.path, a.root, request.body).status
				assert.Contains(t, []int{400, 404, 422}, status, "%s %s", request.method, request.path)
			}

			later := strings.ReplaceAll(articleSchema, "article", "later")
			a.ok("POST", "/api/schema", utils.Must(utils.ParseHJSON[map[string]any]([]byte(later))))
			for _, path := range []string{"/api/config", "/api/schema", "/docs/openapi.json"} {
				assert.NotContains(t, a.ok("GET", path, nil).body, "_schema_version", path)
			}
			activities, err := db.Builder[*fs.Activity](a.DB()).Where(db.EQ("schema_name", "_schema_version")).Count(t.Context())
			require.NoError(t, err)
			assert.Zero(t, activities)
			versions, err := db.Builder[*fs.SchemaVersion](a.DB()).Count(t.Context())
			require.NoError(t, err)
			assert.Equal(t, 2, versions)
			assert.Empty(t, a.deliveries())
		})
	}
}

// The routes of the schemas have the same answers with both stores.
func TestSchemaRoutesWithDatabase(t *testing.T) {
	a := newWebhookApp(t, inDatabase).start()
	later := strings.ReplaceAll(articleSchema, "article", "later")
	body := utils.Must(utils.ParseHJSON[map[string]any]([]byte(later)))
	a.ok("POST", "/api/schema", body)
	assert.Equal(t, 400, a.send("POST", "/api/schema", a.root, body).status, "it exists")
	assert.Equal(t, "later", a.ok("GET", "/api/schema/later", nil).text("name"))

	upper := utils.Must(utils.ParseHJSON[map[string]any]([]byte(later)))
	upper["name"], upper["namespace"] = "LATER", "uppers"
	assert.Equal(t, 400, a.send("POST", "/api/schema", a.root, upper).status, "both would have the same file")

	a.ok("DELETE", "/api/schema/later", nil)
	assert.Contains(t, []int{400, 404}, a.send("GET", "/api/schema/later", a.root, nil).status)
	assert.NoFileExists(t, a.SchemaBuilder().Dir()+"/later.json")
	version, err := db.Builder[*fs.SchemaVersion](a.DB()).Where(db.EQ("version", 3)).Only(t.Context())
	require.NoError(t, err)
	assert.Len(t, version.CreatedBy, 36)
}

func TestSchemaStoreFromTheEnvironment(t *testing.T) {
	clearEnvs(t)
	start := func() (*fastschema.App, error) {
		return fastschema.New(&fs.Config{Dir: tempDir(t), HideResourcesInfo: true, Logger: logger.CreateMockLogger(true)})
	}
	for name, value := range map[string]string{"SCHEMA_STORE": "db", "SCHEMA_KEEP_VERSIONS": "none"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			_, err := start()
			assert.ErrorContains(t, err, name)
		})
	}

	t.Setenv("SCHEMA_STORE", "database")
	t.Setenv("SCHEMA_KEEP_VERSIONS", "7")
	app, err := start()
	require.NoError(t, err)
	defer func() { require.NoError(t, app.Shutdown()) }()
	assert.Equal(t, &fs.SchemaConfig{Store: "database", KeepVersions: 7}, app.Config().SchemaConfig)
}

// The commands for the state must be safe to use before the first start.
func TestSchemaStatusCreatesNothing(t *testing.T) {
	clearEnvs(t)
	dir := t.TempDir()
	status, err := fastschema.ReadSchemaStatus(t.Context(), &fs.Config{Dir: dir})
	require.NoError(t, err)
	assert.Nil(t, status.Current)
	assert.Equal(t, "files", status.Store)
	assert.True(t, status.IsOK())
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}
