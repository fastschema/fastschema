package schemastore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	declaredField = `{"type": "string", "name": "tag_id", "label": "The tag", "optional": true, "sortable": true, "size": 40,
		"setter": "$args.Value", "getter": "$undefined", "validation": {"max_length": 40}}`
	tagRelation = `{"type": "relation", "name": "tag", "label": "Tag", "optional": true,
		"relation": {"schema": "tag", "field": "docs", "type": "o2m", "optional": true}}`
)

// A field can be the column of a relation, which decides about its type. The file keeps what
// was declared.
func TestDeclaredColumnOfARelation(t *testing.T) {
	t.Parallel()
	withStores(t, func(t *testing.T, d *target, store string) {
		withFields := func(name string, fields ...string) string {
			return strings.TrimSuffix(textFields(name), "]}") + "," + strings.Join(fields, ",") + "]}"
		}
		backs := func(schema string) string {
			return `{"type": "relation", "name": "` + schema + `s", "label": "Back", "optional": true,
				"relation": {"schema": "` + schema + `", "field": "tag", "type": "o2m", "owner": true, "optional": true}}`
		}
		dir := appDir(t, map[string]string{
			"tag": withFields("tag", backs("doc"), backs("other")), "doc": withFields("doc", declaredField, tagRelation),
			"other": withFields("other", strings.Replace(tagRelation, "docs", "others", 1)),
		})
		a := d.start(t, dir, store)
		root := a.user
		a.user = nil
		field := func(schema, name string) any {
			var content struct{ Fields []map[string]any }
			require.NoError(t, json.Unmarshal(u.Must(os.ReadFile(filepath.Join(schemasOf(dir), schema+".json"))), &content))
			for _, f := range content.Fields {
				if f["name"] == name {
					return f
				}
			}
			return nil
		}
		var declared any
		require.NoError(t, json.Unmarshal([]byte(declaredField), &declared))
		check := func(step string) {
			t.Helper()
			require.Equal(t, declared, field("doc", "tag_id"), step)
			require.Nil(t, field("other", "tag_id"), step)
			current := u.Must(a.SchemaBuilder().Schema("doc")).Field("tag_id")
			assert.Equal(t, "$undefined", current.Getter, step)
			assert.Equal(t, "uuid", current.Type.String(), step)
		}
		// The API returns what the relation made of the field, and clients send it back.
		returned := func(name string) string {
			return string(u.Must(json.Marshal(u.Must(a.SchemaBuilder().Schema(name)))))
		}

		check("start")
		require.NoError(t, a.update("doc", withFields("doc", declaredField, tagRelation, `{"type": "string", "name": "a", "label": "A", "optional": true}`)))
		check("update with the declaration")
		require.NoError(t, a.update("doc", returned("doc")))
		check("update with the result of the API")
		require.NoError(t, a.update("other", returned("other")))
		check("update of a schema with a generated column")
		require.NoError(t, a.create(withFields("page", strings.NewReplacer(`"tag",`, `"doc",`, `"docs"`, `"pages"`).Replace(tagRelation))))
		check("creation of a schema with a relation")
		require.NoError(t, a.importSchema(withFields("book", strings.NewReplacer(`"tag",`, `"doc",`, `"docs"`, `"books"`).Replace(tagRelation))))
		check("import of a schema with a relation")
		a.stop()
		a = d.start(t, dir, store)
		check("restart")

		a.user = root
		require.NoError(t, a.update("doc", returned("doc")))
		check("update by a root user")
		data := updateData(t, returned("doc"))
		data.Data.Field("tag_id").Label, data.Data.Field("tag_id").Getter = "Changed", `"b"`
		_, err := a.Services().Schema().Update(a.request("doc"), data)
		require.NoError(t, err)
		changed := field("doc", "tag_id").(map[string]any)
		assert.Equal(t, []any{"Changed", `"b"`, "string", 40.0}, []any{changed["label"], changed["getter"], changed["type"], changed["size"]})

		_, err = a.Services().Schema().Delete(a.request("tag"), nil)
		require.NoError(t, err)
		assert.Equal(t, changed, field("doc", "tag_id"), "without the relation")
	})
}
