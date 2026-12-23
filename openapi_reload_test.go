package fastschema_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The documentation is generated when somebody reads it, not with each change of
// a schema.
func TestReloadUpdatesOpenAPISpec(t *testing.T) {
	clearEnvs(t)
	app, err := fastschema.New(&fs.Config{Dir: t.TempDir(), HideResourcesInfo: true})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, app.Shutdown()) })

	spec, err := app.CreateOpenAPISpec()
	require.NoError(t, err)
	assert.NotContains(t, string(spec), "/api/content/note/")

	require.NoError(t, os.WriteFile(filepath.Join(app.Dir(), "data", "schemas", "note.json"), []byte(`{
		"name": "note", "namespace": "notes", "label_field": "name",
		"fields": [{"type": "string", "name": "name", "label": "Name"}]
	}`), 0o600))
	require.NoError(t, app.Reload(context.Background(), nil))
	spec, err = app.CreateOpenAPISpec()
	require.NoError(t, err)
	assert.Contains(t, string(spec), "/api/content/note/")

	// A resource that can not be documented does not stop the change of a schema.
	app.Resources().Add(fs.Get("/broken/:id", func(fs.Context, any) (any, error) { return nil, nil }))
	assert.NoError(t, app.Reload(context.Background(), nil))
	_, err = app.CreateOpenAPISpec()
	assert.ErrorContains(t, err, "missing param id")
}

func BenchmarkReload(b *testing.B) {
	app, err := fastschema.New(&fs.Config{Dir: b.TempDir(), HideResourcesInfo: true})
	require.NoError(b, err)
	b.Cleanup(func() { assert.NoError(b, app.Shutdown()) })
	b.ReportAllocs()
	for b.Loop() {
		if err := app.Reload(b.Context(), nil); err != nil {
			b.Fatal(err)
		}
	}
}
