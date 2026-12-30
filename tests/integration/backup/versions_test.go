package backup

import (
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const pageJSON = `{"name": "page", "namespace": "pages", "label_field": "title", "versions": {}, "fields": [
	{"type": "string", "name": "title", "label": "Title"},
	{"type": "bool", "name": "public", "label": "Public"},
	{"type": "int64", "name": "views", "label": "Views"},
	{"type": "float64", "name": "score", "label": "Score"},
	{"type": "time", "name": "day", "label": "Day"},
	{"type": "json", "name": "data", "label": "Data"},
	{"type": "relation", "name": "parent", "label": "Parent", "optional": true, "relation": {"type": "o2m", "schema": "page", "field": "children"}},
	{"type": "relation", "name": "children", "label": "Children", "optional": true, "relation": {"type": "o2m", "schema": "page", "field": "parent", "owner": true}}
]}`

// The versions of a record belong to it in the new database, too.
func TestVersionsAfterRestore(t *testing.T) {
	t.Parallel()
	for from, to := range map[string]string{"sqlite": "postgres18", "postgres18": "mysql8", "mysql8": "mariadb11", "mariadb11": "sqlite"} {
		t.Run(from+" to "+to, func(t *testing.T) {
			parallel(t)
			s := startServer(t, configFor(appDir(t, map[string]string{"page": pageJSON}), newDatabase(t, from), "files"), t.TempDir(), true)
			ok := func(s *server, method, path, body string) map[string]any {
				t.Helper()
				status, data := s.send(method, path, body)
				require.Equal(t, 200, status, "%s %s", method, path)
				return data
			}
			parent := ok(s, "POST", "/api/content/page", `{"title": "Parent", "public": true, "views": 1, "score": 1, "day": "2026-01-01T00:00:00Z", "data": []}`)
			page := ok(s, "POST", "/api/content/page", `{"title": "First", "public": true, "views": 9007199254740993, "score": 0.1,
				"day": "2026-01-02T03:04:05Z", "data": {"b": [1, null]}, "parent": {"id": "`+parent["id"].(string)+`"}}`)
			path := "/api/content/page/" + page["id"].(string)
			ok(s, "PUT", path, `{"title": "Second", "public": false, "views": 2, "score": 2, "day": "2027-01-01T00:00:00Z", "data": 1, "parent": null}`)
			first, second := ok(s, "GET", path+"/versions/1", "")["data"], ok(s, "GET", path+"/versions/2", "")["data"]
			require.NotEqual(t, first, second)

			_, id := s.begin()
			done := s.wait(id)
			require.Equal(t, "success", done["state"], done["error"])
			target := configFor(appDir(t, nil), newDatabase(t, to), "files")
			_, err := fastschema.RestoreBackup(t.Context(), target, filepath.Join(s.Config().BackupConfig.Dir, done["file"].(string)), passphrase)
			require.NoError(t, err)

			restored := startServer(t, target, t.TempDir(), false)
			assert.Equal(t, first, ok(restored, "GET", path+"/versions/1", "")["data"])
			assert.Equal(t, second, ok(restored, "GET", path+"/versions/2", "")["data"])
			ok(restored, "POST", path+"/versions/1/restore", "{}")
			assert.EqualValues(t, 3, ok(restored, "GET", path+"/versions", "")["total"], "the stored state is known, so there is no baseline")
			assert.Empty(t, ok(restored, "GET", path+"/versions/1?compare=current", "")["changed"])
			assert.Equal(t, "First", ok(restored, "GET", path, "")["title"])
		})
	}
}
