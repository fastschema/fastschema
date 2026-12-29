package validation

import (
	"testing"

	"github.com/fastschema/fastschema/db"
	u "github.com/fastschema/fastschema/pkg/utils"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testSetters(t *testing.T, client db.Client) {
	model := u.Must(client.Model("item"))
	for data, want := range map[string]any{
		`{"secret": "a"}`:                          "hash of a",
		`{"$set": {"secret": "a"}}`:                "hash of a",
		`{"secret": "a", "$set": {"secret": "b"}}`: "hash of b",
		`{"$set": {"secret": "b"}, "secret": "a"}`: "hash of a",
		`{"$set": {"secret": "", "title": "New"}}`: "hash of old",
		`{"$clear": {"secret": true}}`:             nil,
	} {
		id := u.Must(model.CreateFromJSON(h.Ctx(), `{"title": "Shirt", "secret": "old"}`))
		require.NoError(t, add(t, client, id, data), data)
		assert.Equal(t, want, u.Must(model.Query(db.EQ("id", id)).First(h.Ctx())).Get("secret"), data)
	}
}
