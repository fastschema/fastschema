package fastschema_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The connection that reads the schemas is the first one, so it has the limit too.
func TestRestrictFilesWithSchemasInDatabase(t *testing.T) {
	restricted := func(client db.Client) *fs.Config {
		config := &fs.Config{DB: client, PluginConfig: &fs.PluginConfig{RestrictFiles: true}}
		inDatabase(config)
		return config
	}
	limited := func(config *db.Config) { config.SQLiteOnlyMainFile = true }
	for name, config := range map[string]*fs.Config{
		"own client": restricted(nil), "ready client": restricted(newReadyClient(t, limited)),
	} {
		t.Run(name, func(t *testing.T) {
			app := newAppWithConfig(t, config)
			target := filepath.ToSlash(filepath.Join(t.TempDir(), "other.db"))
			for range 2 {
				_, err := app.DB().Exec(t.Context(), "VACUUM INTO '"+target+"'")
				assert.ErrorContains(t, err, "APP_PLUGIN_RESTRICT_FILES")
				require.NoError(t, app.Reload(t.Context(), nil))
			}
			assert.NoFileExists(t, target)
		})
	}

	ready := newReadyClient(t, func(*db.Config) {})
	defer func() { require.NoError(t, ready.Close()) }()
	for _, client := range []db.Client{ready, &fixedClient{ready}} {
		clearEnvs(t)
		config := restricted(client)
		config.Dir, config.HideResourcesInfo = t.TempDir(), true
		_, err := fastschema.New(config)
		assert.ErrorContains(t, err, "SQLiteOnlyMainFile")
	}
	versions, err := db.Builder[*fs.SchemaVersion](ready).Count(t.Context())
	require.NoError(t, err)
	assert.Zero(t, versions, "refused before the schemas are stored")
}

// The commands for the schemas do not start the app, but they use the same settings.
func TestSchemaCommandsWithRestrictedFiles(t *testing.T) {
	clearEnvs(t)
	t.Setenv("APP_KEY", strings.Repeat("k", 32))
	t.Setenv("SCHEMA_STORE", "database")
	t.Setenv("APP_PLUGIN_RESTRICT_FILES", "true")
	dir := t.TempDir()
	schemas := filepath.Join(dir, "data", "schemas")
	require.NoError(t, os.MkdirAll(schemas, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(schemas, "later.json"), []byte(strings.ReplaceAll(articleSchema, "article", "later")), 0o600))
	config := func() *fs.Config { return &fs.Config{Dir: dir, HideResourcesInfo: true} }

	imported, err := fastschema.ImportSchemas(config(), "", false)
	require.NoError(t, err)
	assert.EqualValues(t, 1, imported.Version)
	exported, err := fastschema.ExportSchemas(t.Context(), config(), t.TempDir(), 0, false)
	require.NoError(t, err)
	assert.Equal(t, 1, exported.Schemas)
	status, err := fastschema.ReadSchemaStatus(t.Context(), config())
	require.NoError(t, err)
	assert.True(t, status.IsOK())

	t.Setenv("APP_PLUGIN_RESTRICT_FILES", "perhaps")
	_, err = fastschema.ReadSchemaStatus(t.Context(), config())
	assert.ErrorContains(t, err, "APP_PLUGIN_RESTRICT_FILES")
}

// guardPlugin fails every statement on the table of the schemas that it is told about.
const guardPlugin = `
const check = (c, option) => { if (JSON.stringify(option).includes('_schema_version')) throw new Error('seen'); };
const record = (c, schema) => { if (schema.name === '_schema_version') throw new Error('seen'); };
const Config = config => {
	for (const hook of ['OnPreDBQuery', 'OnPostDBQuery', 'OnPreDBExec', 'OnPostDBExec']) config[hook](check);
	for (const hook of ['OnPreDBCreate', 'OnPostDBCreate', 'OnPreDBUpdate', 'OnPreDBDelete']) config[hook](record);
};
export default { Config, check, record };
`

func TestPluginsDoNotSeeTheSchemaStore(t *testing.T) {
	for _, store := range []string{"files", "database"} {
		for _, restrict := range []bool{false, true} {
			t.Run(store, func(t *testing.T) {
				start := func(script string) (*fastschema.App, error) {
					clearEnvs(t)
					dir := t.TempDir()
					plugin := filepath.Join(dir, "data", "plugins", "guard")
					require.NoError(t, os.MkdirAll(plugin, 0o755))
					require.NoError(t, os.WriteFile(filepath.Join(plugin, "plugin.js"), []byte(script), 0o600))
					return fastschema.New(&fs.Config{
						Dir: dir, HideResourcesInfo: true,
						SchemaConfig: &fs.SchemaConfig{Store: store}, PluginConfig: &fs.PluginConfig{RestrictFiles: restrict},
					})
				}
				app, err := start(guardPlugin)
				require.NoError(t, err)
				defer func() { require.NoError(t, app.Shutdown()) }()
				_, err = app.DB().Query(t.Context(), "SELECT version FROM _schema_versions")
				require.ErrorContains(t, err, "seen", "the hooks work")

				writeSchema(t, app, "note", "")
				require.NoError(t, app.Reload(t.Context(), nil))
				versions := 0
				require.NoError(t, app.DB().DB().QueryRow("SELECT COUNT(*) FROM _schema_versions").Scan(&versions))
				assert.Positive(t, versions)

				for _, key := range []string{"schema_config", "Schema_Config"} {
					_, err = start(`const Config = config => config.Set({ ` + key + `: { store: 'files' } }); export default { Config };`)
					assert.ErrorContains(t, err, "schema_config can not be changed by a plugin")
				}
			})
		}
	}
}
