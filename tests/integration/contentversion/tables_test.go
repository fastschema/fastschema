package contentversion

import (
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// PostgreSQL cuts the names of tables, and a migration only knows the short ones. New schemas
// cannot have such names anymore.
func TestLongTableNames(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		if d.config.Driver == "mysql" {
			t.Skip("MySQL refuses such names")
		}
		withStores(t, d, func(t *testing.T, d *target, store func(*fs.Config)) {
			long, other := strings.Repeat("a", 70), strings.Repeat("b", 70)
			a := d.start(t, appDir(t, map[string]string{"item": titledSchema("item", long), "page": titledSchema("page", other)}), store)
			path := "/api/content/item/" + a.create("item", map[string]any{"title": "x"})
			a.ok("PUT", path, map[string]any{"title": "y"})
			require.NoError(t, a.Services().Version().Cleanup(t.Context(), time.Now()))
			status, answer := a.change("item", nil, nil, func(data map[string]any) { data["namespace"] = "items" })
			require.Equal(t, 200, status, answer)
			a.ok("PUT", path, map[string]any{"title": "z"})
			assert.EqualValues(t, 3, a.ok("GET", path+"/versions", nil)["total"])
			assert.Equal(t, "x", a.versionData(path, 1)["title"])

			a.create("page", map[string]any{"title": "x"})
			a.ok("DELETE", "/api/schema/page", nil)
			count, err := a.Services().Version().Purge(t.Context(), other)
			require.NoError(t, err)
			assert.Equal(t, 1, count)
		})
	})
}
