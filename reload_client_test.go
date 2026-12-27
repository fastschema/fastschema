package fastschema_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newAppWithClient returns an app that got a ready client instead of a DBConfig.
func newAppWithClient(t *testing.T, client db.Client) *fastschema.App {
	t.Helper()
	return newAppWithConfig(t, &fs.Config{DB: client})
}

func newAppWithConfig(t *testing.T, config *fs.Config) *fastschema.App {
	t.Helper()
	clearEnvs(t)
	config.Dir, config.HideResourcesInfo = t.TempDir(), true
	app, err := fastschema.New(config)
	require.NoError(t, err)
	shutdownAfter(t, app)
	return app
}

func newReadyClient(t *testing.T, change func(config *db.Config)) db.Client {
	t.Helper()
	config := &db.Config{
		Driver: "sqlite", Name: filepath.Join(t.TempDir(), "client.db"), MigrationDir: t.TempDir(),
		Hooks: func() *db.Hooks { return &db.Hooks{} },
	}
	change(config)
	client, err := entdbadapter.NewClient(config, utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...)))
	require.NoError(t, err)
	return client
}

func writeSchema(t *testing.T, app *fastschema.App, name, fields string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(app.SchemaBuilder().Dir(), name+".json"), []byte(`{
		"name": "`+name+`", "namespace": "`+name+`s", "label_field": "name",
		"fields": [{"type": "string", "name": "name", "label": "Name"}`+fields+`]
	}`), 0o600))
}

func TestReloadWithReadyClient(t *testing.T) {
	for name, withoutForeignKeys := range map[string]bool{"foreign keys": false, "no foreign keys": true} {
		t.Run(name, func(t *testing.T) {
			created := []string{}
			hooks := &db.Hooks{PostDBCreate: []db.PostDBCreate{
				func(_ context.Context, s *schema.Schema, _ *entity.Entity, _ any) error {
					created = append(created, s.Name)
					return nil
				},
			}}
			app := newAppWithClient(t, newReadyClient(t, func(config *db.Config) {
				config.DisableForeignKeys = withoutForeignKeys
				config.Hooks = func() *db.Hooks { return hooks }
			}))
			writeSchema(t, app, "shelf", `, {"type": "relation", "name": "notes", "label": "Notes", "optional": true,
				"relation": {"schema": "note", "field": "shelf", "type": "o2m", "owner": true}}`)
			writeSchema(t, app, "note", `, {"type": "relation", "name": "shelf", "label": "Shelf", "optional": true,
				"relation": {"schema": "shelf", "field": "notes", "type": "o2m"}}`)

			require.NoError(t, app.Reload(t.Context(), nil))
			require.NoError(t, app.Reload(t.Context(), nil))

			_, err := db.Create[*entity.Entity](t.Context(), app.DB(), entity.New().Set("name", "one"), "note")
			require.NoError(t, err)
			assert.Equal(t, []string{"note"}, created, "the hooks of the client")

			// The client says if there are foreign keys.
			keys, err := app.DB().Query(t.Context(), "SELECT * FROM pragma_foreign_key_list('notes')")
			require.NoError(t, err)
			assert.Equal(t, withoutForeignKeys, len(keys) == 0)
		})
	}
}

func TestReloadIgnoresDBConfigOfReadyClient(t *testing.T) {
	for _, withoutForeignKeys := range []bool{true, false} {
		app := newAppWithConfig(t, &fs.Config{
			DB:       newReadyClient(t, func(config *db.Config) { config.DisableForeignKeys = withoutForeignKeys }),
			DBConfig: &db.Config{Driver: "sqlite", DisableForeignKeys: !withoutForeignKeys},
		})
		require.NoError(t, app.Reload(t.Context(), nil))
		keys, err := app.DB().Query(t.Context(), "SELECT * FROM pragma_foreign_key_list('permissions')")
		require.NoError(t, err)
		assert.Equal(t, withoutForeignKeys, len(keys) == 0)
	}
}

func TestFailedReloadWithReadyClient(t *testing.T) {
	app := newAppWithClient(t, newReadyClient(t, func(*db.Config) {}))
	client, builder := app.DB(), app.SchemaBuilder()
	writeSchema(t, app, "note", "")
	assert.Error(t, app.Reload(t.Context(), &db.Changes{RenameTables: []*db.RenameItem{{From: "missing", To: "new"}}}))
	assert.Same(t, client, app.DB())
	assert.Same(t, builder, app.SchemaBuilder())
	_, err := db.Create[*fs.Role](t.Context(), app.DB(), entity.New().Set("name", "editor"))
	assert.NoError(t, err)

	assert.NoError(t, app.Reload(t.Context(), nil))
}

// fixedClient is a client of an app that has no config and that cannot be reloaded.
type fixedClient struct{ db.Client }

func (c *fixedClient) Config() *db.Config { return nil }

func (c *fixedClient) Reload(context.Context, *schema.Builder, *db.Changes, bool, ...bool) (db.Client, error) {
	return nil, nil
}

func TestReloadWithFixedClient(t *testing.T) {
	client := &fixedClient{newReadyClient(t, func(*db.Config) {})}
	app := newAppWithClient(t, client)
	assert.ErrorContains(t, app.Reload(t.Context(), nil), "cannot be reloaded")
	assert.Same(t, client, app.DB())
	assert.Equal(t, 1, utils.Must(app.DB().Query(t.Context(), "SELECT 1 AS one"))[0].Data().Len())
}
