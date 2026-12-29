package fastschema_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The setting for the files of plugins also limits the SQL, for the whole app.
func TestRestrictFilesLimitsSQLite(t *testing.T) {
	for _, restrict := range []bool{false, true} {
		app := newAppWithConfig(t, &fs.Config{PluginConfig: &fs.PluginConfig{RestrictFiles: restrict}})
		other := filepath.ToSlash(filepath.Join(t.TempDir(), "other.db"))
		check := func() {
			_, err := app.DB().Exec(t.Context(), "VACUUM INTO '"+other+"'")
			if !restrict {
				require.NoError(t, err)
				require.NoError(t, os.Remove(other))
				return
			}
			for _, query := range []string{"VACUUM INTO '" + other + "'", "ATTACH '" + other + "' AS other", "VACUUM"} {
				_, err = app.DB().Exec(t.Context(), query)
				assert.ErrorContains(t, err, "not permitted", query)
				assert.ErrorContains(t, err, "APP_PLUGIN_RESTRICT_FILES", query)
			}
			assert.NoFileExists(t, other)
		}
		check()
		writeSchema(t, app, "note", "")
		require.NoError(t, app.Reload(t.Context(), nil))
		check()
		_, err := db.Create[*entity.Entity](t.Context(), app.DB(), entity.New().Set("name", "one"), "note")
		require.NoError(t, err)
	}
}

func TestRestrictFilesWithReadyClient(t *testing.T) {
	config := func(client db.Client) *fs.Config {
		return &fs.Config{DB: client, PluginConfig: &fs.PluginConfig{RestrictFiles: true}}
	}
	newAppWithConfig(t, config(newReadyClient(t, func(config *db.Config) { config.SQLiteOnlyMainFile = true })))

	ready := newReadyClient(t, func(*db.Config) {})
	for _, client := range []db.Client{ready, &fixedClient{ready}} {
		clearEnvs(t)
		appConfig := config(client)
		appConfig.Dir, appConfig.HideResourcesInfo = t.TempDir(), true
		_, err := fastschema.New(appConfig)
		assert.ErrorContains(t, err, "SQLiteOnlyMainFile")
	}
	assert.NoError(t, ready.Close())
}
