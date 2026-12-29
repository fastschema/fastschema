package fastschema_test

import (
	"strings"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A schema that exists loads also if new records could not be read with its default.
func TestStartWithInvalidDefault(t *testing.T) {
	a := newWebhookApp(t, func(config *fs.Config) {
		schema := strings.NewReplacer("article", "note", `"fields": [`,
			`"fields": [{"type": "bool", "name": "done", "label": "Done", "optional": true, "default": "yes"},`).Replace(articleSchema)
		require.NoError(t, utils.WriteFile(config.Dir+"/data/schemas/note.json", schema))
	})
	assert.Len(t, a.logged("schema 'note', field 'done': the default cannot be used: Done must be true or false"), 1)
	assert.Len(t, a.logged("the default cannot be used"), 1)
	a.ok("POST", "/api/content/note", map[string]any{"title": "a", "done": true})
	assert.Equal(t, 1.0, a.ok("GET", "/api/content/note", nil).get("total"))
}
