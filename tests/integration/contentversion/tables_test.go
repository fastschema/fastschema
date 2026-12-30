package contentversion

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// PostgreSQL cuts the names of tables, and a migration only knows the short ones. New schemas
// cannot have such names, but files from before can.
func TestLongTableNames(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		if d.config.Driver == "mysql" {
			t.Skip("MySQL refuses such names")
		}
		long := strings.Repeat("a", 70)
		stored := long
		if d.config.Driver == "pgx" {
			stored = long[:63]
		}
		a := d.start(t, appDir(t, map[string]string{"item": titledSchema("item", long)}))
		id := a.create("item", map[string]any{"title": "x"})
		a.ok("PUT", "/api/content/item/"+id, map[string]any{"title": "y"})
		require.NoError(t, a.Services().Version().Cleanup(t.Context(), time.Now()))
		assert.Equal(t, "1 create, 2 update", a.versions(stored, id))
		assert.EqualValues(t, 2, a.ok("GET", "/api/content/item/"+id+"/versions", nil)["total"])

		count, err := a.Services().Version().Purge(t.Context(), long)
		require.NoError(t, err)
		assert.Equal(t, 2, count)
	})
}
