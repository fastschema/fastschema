package schemastore

import (
	"net/http"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type upload struct {
	*request
	content string
}

func (u *upload) Files() ([]*fs.File, error) {
	return []*fs.File{{Name: "schema.json", Size: uint64(len(u.content)), Reader: strings.NewReader(u.content)}}, nil
}

// New schemas with a default that cannot be read are refused, the ones that exist only get a
// warning. That does not depend on the place of the schemas.
func TestInvalidDefaults(t *testing.T) {
	t.Parallel()
	for _, store := range []string{"files", "database"} {
		t.Run(store, func(t *testing.T) {
			onEachKind(t, func(t *testing.T, d *target) {
				values := map[string][3]string{ // A database refuses other values itself.
					"sqlite": {"bool", `"yes"`, `"no"`}, "mysql": {"bool", "5", "6"}, "pgx": {"float64", `"NaN"`, `"Infinity"`},
				}[d.config.Driver]
				field := `{"type": "` + values[0] + `", "name": "done", "label": "Done", "optional": true, "default": ` + values[1] + `}`
				const warning = "', field 'done': the default cannot be used"
				note, other := withField(noteJSON, field), strings.ReplaceAll(withField(noteJSON, field), "note", "other")
				dir := appDir(t, map[string]string{"note": note})
				a := d.start(t, dir, store)
				assert.Equal(t, 1, strings.Count(a.logs(), "schema 'note"+warning))
				versions := a.versions()

				assert.Equal(t, http.StatusBadRequest, statusOf(a.create(other)))
				assert.Equal(t, http.StatusBadRequest, statusOf(a.update("note", withField(noteJSON, strings.Replace(field, values[1], values[2], 1)))))
				assert.Equal(t, versions, a.versions())
				require.NoError(t, a.update("note", strings.Replace(note, `"Body"`, `"Text"`, 1)))
				require.NoError(t, a.update("note", strings.Replace(note, `"name": "done"`, `"name": "ready"`, 1), "done", "ready"))

				_, err := a.Services().Schema().Import(&upload{request: a.request(""), content: other}, nil)
				require.NoError(t, err)
				assert.Contains(t, a.logs(), "schema 'other"+warning)
				assert.Len(t, a.versions(), len(versions)+3)
				a.stop()
				if store == "database" {
					files := appDir(t, map[string]string{"more": strings.ReplaceAll(note, "note", "more")})
					_, err := fastschema.ImportSchemas(d.configFor(dir, store), schemasOf(files), true)
					require.NoError(t, err)
					a = d.start(t, dir, store)
					assert.Equal(t, 1, strings.Count(a.logs(), "the default cannot be used"))
					assert.Contains(t, a.logs(), "schema 'more"+warning)
				}
			})
		})
	}
}
