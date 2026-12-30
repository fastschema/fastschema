package fastschema_test

import (
	"os"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The API is not the only one that writes: a plugin, Go code and a bulk update make versions
// too. Only a request has an author.
func TestContentVersionsOfOtherWriters(t *testing.T) {
	a := newVersionsApp(t, func(config *fs.Config) {
		require.NoError(t, utils.MkDirs(config.Dir+"/data/plugins/writer"))
		require.NoError(t, os.WriteFile(config.Dir+"/data/plugins/writer/plugin.js", []byte(`
			const rename = c => {
				$db().Builder("post").Where({ id: c.Arg("id") }).Update(c, { title: "plugin" });
				return "ok";
			};
			const Config = config => {};
			const Init = plugin => { plugin.resources.Find('api').Group('writer').Add(rename, { public: true }); };
			export default { Config, Init, rename };
		`), 0o600))
	})
	one, two := a.create("post", map[string]any{"title": "a"}), a.create("post", map[string]any{"title": "b"})
	author := func(id string) string {
		versions := a.stored(id)
		last := versions[len(versions)-1]
		return last.ActorType + utils.If(last.ActorID == nil, "", " with ID")
	}

	a.ok("GET", "/api/writer/rename?id="+one, nil)
	assert.Equal(t, "1 create, 2 update", a.steps(one))
	assert.Equal(t, "user with ID", author(one))
	require.Equal(t, 200, a.send("GET", "/api/writer/rename?id="+two, "", nil).status)
	assert.Equal(t, "guest", author(two))

	_, err := db.Builder[*entity.Entity](a.DB(), "post").Where(db.EQ("id", one)).Update(t.Context(), entity.New().Set("title", "code"))
	require.NoError(t, err)
	assert.Equal(t, "system", author(one))
	assert.Equal(t, "code", versionData(t, a.stored(one)[2])["title"])

	a.ok("PUT", "/api/content/post/update?filter="+`{"views":{"$null":true}}`, map[string]any{"views": 7})
	assert.Equal(t, "1 create, 2 update, 3 update, 4 update", a.steps(one))
	assert.Equal(t, "1 create, 2 update, 3 update", a.steps(two))
	assert.Equal(t, "user with ID", author(two))
}

func TestContentVersionsWithSoftDeletes(t *testing.T) {
	a := newVersionsApp(t, func(config *fs.Config) {
		config.DBConfig = &db.Config{Driver: "sqlite", Name: config.Dir + "/test.db", UseSoftDeletes: true}
	})
	id := a.create("post", map[string]any{"title": "a"})
	a.ok("DELETE", "/api/content/post/"+id, nil)
	assert.Equal(t, "1 create", a.steps(id), "the record can come back")
	assert.Equal(t, 404, a.send("GET", "/api/content/post/"+id+"/versions", a.root, nil).status)
}
