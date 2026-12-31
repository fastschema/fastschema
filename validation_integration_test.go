package fastschema_test

import (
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

// New rules neither change the table nor the records in it, also without migrations.
func TestRulesDoNotChangeTheDatabase(t *testing.T) {
	clearEnvs(t)
	const rules = `, "validation": {"max_length": 5}`
	note := `{"name": "note", "namespace": "notes", "label_field": "name", "fields": [
		{"type": "string", "name": "name", "label": "Name"` + rules + `},
		{"type": "string", "name": "text", "label": "Text", "optional": true}]}`
	dir := t.TempDir()
	file := filepath.Join(dir, "data", "schemas", "note.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
	require.NoError(t, os.WriteFile(file, []byte(strings.Replace(note, rules, "", 1)), 0o600))

	start := func(mode string) *fastschema.App {
		app, err := fastschema.New(&fs.Config{Dir: dir, HideResourcesInfo: true, DBConfig: &db.Config{
			Driver: "sqlite", Name: filepath.Join(dir, "data", "test.db"), MigrationMode: mode,
		}})
		require.NoError(t, err)
		return app
	}
	tables := func(app *fastschema.App) string {
		rows := utils.Must(app.DB().Query(t.Context(), "SELECT sql FROM sqlite_master ORDER BY name"))
		return strings.Join(utils.Map(rows, func(e *entity.Entity) string { return e.String() }), "\n")
	}

	app := start("auto")
	id := utils.Must(utils.Must(app.DB().Model("note")).Create(t.Context(), entity.New().Set("name", "Too long")))
	before := tables(app)
	require.NoError(t, os.WriteFile(file, []byte(note), 0o600))
	require.NoError(t, app.Reload(t.Context(), nil))
	assert.Equal(t, before, tables(app))
	require.NoError(t, app.Shutdown())

	app = start("manual")
	t.Cleanup(func() { assert.NoError(t, app.Shutdown()) })
	assert.Equal(t, before, tables(app))
	notes := db.Builder[*entity.Entity](app.DB(), "note").Where(db.EQ("id", id))
	_, err := notes.Update(t.Context(), entity.New().Set("text", "x"))
	assert.NoError(t, err)
	assert.Equal(t, "Too long", utils.Must(notes.First(t.Context())).Get("name"))
	_, err = notes.Update(t.Context(), entity.New().Set("name", "Too long"))
	assert.NotNil(t, schema.AsValidationError(err))
}
