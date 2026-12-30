package contentversion

import (
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const allTypes = `{"name": "item", "namespace": "items", "label_field": "title", "versions": {}, "fields": [
	{"type": "string", "name": "title", "label": "Title"},
	{"type": "bool", "name": "flag", "label": "Flag", "optional": true},
	{"type": "time", "name": "at", "label": "At", "optional": true},
	{"type": "json", "name": "data", "label": "Data", "optional": true},
	{"type": "uuid", "name": "ref", "label": "Ref", "optional": true},
	{"type": "text", "name": "body", "label": "Body", "optional": true},
	{"type": "enum", "name": "state", "label": "State", "optional": true,
		"enums": [{"value": "on", "label": "On"}, {"value": "off", "label": "Off"}]},
	{"type": "int8", "name": "tiny", "label": "Tiny", "optional": true},
	{"type": "int64", "name": "big", "label": "Big", "optional": true},
	{"type": "uint64", "name": "huge", "label": "Huge", "optional": true},
	{"type": "float32", "name": "half", "label": "Half", "optional": true},
	{"type": "float64", "name": "ratio", "label": "Ratio", "optional": true},
	{"type": "relation", "name": "friends", "label": "Friends", "optional": true,
		"relation": {"schema": "item", "field": "friends", "type": "m2m", "owner": true, "optional": true}},
	{"type": "relation", "name": "parent", "label": "Parent", "optional": true,
		"relation": {"schema": "item", "field": "children", "type": "o2m", "owner": false, "optional": true}},
	{"type": "relation", "name": "children", "label": "Children", "optional": true,
		"relation": {"schema": "item", "field": "parent", "type": "o2m", "owner": true, "optional": true}}
]}`

// Every type of field comes back as it was, and reading it twice is no change.
func TestValues(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{"item": allTypes}))
		friend := a.create("item", map[string]any{"title": "friend", "half": 0.1})
		first := map[string]any{
			"title": "Café <b>'\"\\ \U0001F600", "flag": true, "at": "2026-01-02T03:04:05Z", "data": map[string]any{"b": []any{1.5, nil, "x"}, "a": "<&>"},
			"ref": "0190a000-0000-7000-8000-000000000001", "body": "line\nline", "state": "on", "tiny": -5, "big": int64(9007199254740993),
			"huge": int64(9007199254740995), "half": 0.1, "ratio": 0.30000000000000004,
			"friends": []map[string]any{{"id": friend}}, "parent": map[string]any{"id": friend},
		}
		id := a.create("item", first)
		path := "/api/content/item/" + id
		before := a.ok("GET", path, nil)
		a.ok("PUT", path, map[string]any{"title": first["title"], "half": first["half"], "at": first["at"]})
		assert.Equal(t, "1 create", a.versions("items", id), "the values are the same")
		// The transaction of a caller reads them in another way.
		require.NoError(t, db.WithTx(a.DB(), t.Context(), func(tx db.Client) error {
			_, err := db.Builder[*entity.Entity](tx, "item").Where(db.In("id", []any{id, friend})).
				Update(t.Context(), entity.New().Set("half", first["half"]))
			return err
		}))
		assert.Equal(t, "1 create", a.versions("items", id))
		assert.Equal(t, "1 create", a.versions("items", friend))

		stored, err := db.Builder[*fs.ContentVersion](a.DB()).Where(db.EQ("record_id", id)).First(t.Context())
		require.NoError(t, err)
		assert.Contains(t, stored.Data, `"big":9007199254740993`)
		assert.Contains(t, stored.Data, `"huge":9007199254740995`)
		assert.Contains(t, stored.Data, `"at":"2026-01-02T03:04:05Z"`)
		assert.Contains(t, stored.Data, `"friends":["`+friend+`"]`)
		assert.NotContains(t, stored.Data, "children", "the relation is a column of the other records")

		clear := map[string]any{"title": "other", "friends": map[string]any{"$clear": true}, "parent": map[string]any{"$clear": true}}
		empty := map[string]any{}
		for _, name := range []string{"flag", "at", "data", "ref", "body", "state", "tiny", "big", "huge", "half", "ratio"} {
			empty[name] = nil
		}
		clear["$set"] = empty
		a.ok("PUT", path, clear)
		require.Nil(t, a.ok("GET", path, nil)["big"])

		answer := a.ok("POST", path+"/versions/1/restore", nil)
		assert.Empty(t, answer["skipped"])
		assert.Len(t, answer["restored"], 14)
		after := a.ok("GET", path, nil)
		for name := range before {
			if name != "updated_at" {
				assert.Equal(t, before[name], after[name], name)
			}
		}
		versions, err := db.Builder[*fs.ContentVersion](a.DB()).Where(db.EQ("record_id", id)).Get(t.Context())
		require.NoError(t, err)
		require.Len(t, versions, 3)
		hashes := map[int64]string{}
		for _, version := range versions {
			hashes[version.Number] = version.Hash
		}
		assert.Equal(t, hashes[1], hashes[3])
	})
}
