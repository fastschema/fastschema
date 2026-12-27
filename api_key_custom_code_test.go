package fastschema_test

import (
	"os"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Code that only asks if there is a user accepts every key, whatever its roles are. It
// must be able to tell a key from a person.
func TestAPIKeyInCustomCode(t *testing.T) {
	a := newAPIKeyApp(t, func(app *fastschema.App, config *fs.Config) {
		if app != nil {
			app.API().Add(fs.Get("members", func(c fs.Context, _ any) (string, error) {
				if c.User() == nil {
					return "guest", nil
				}
				return utils.If(c.User().IsAPIKey(), "key", "person"), nil
			}, &fs.Meta{Public: true}))
			app.API().Add(fs.Post("logout-all", app.Services().Auth().LogoutAll, &fs.Meta{Public: true}))
			return
		}
		require.NoError(t, utils.MkDirs(config.Dir+"/data/plugins/who"))
		require.NoError(t, os.WriteFile(config.Dir+"/data/plugins/who/plugin.js", []byte(`
			const who = c => {
				const user = c.User();
				return user ? { provider: user.provider, username: user.username } : { provider: "guest" };
			};
			const Config = config => {};
			const Init = plugin => { plugin.resources.Find('api').Group('who').Add(who, { public: true }); };
			export default { Config, Init, who };
		`), 0o600))
	})
	key, _ := a.createKey(a.createRole("nothing"))
	for token, want := range map[string][2]string{"": {"guest", "guest"}, a.user: {"person", "local"}, key: {"key", "api_key"}} {
		assert.Equal(t, want[0], a.send("GET", "/api/members", token, nil).data)
		resp := a.send("GET", "/api/who/who", token, nil)
		require.Equal(t, 200, resp.status, resp.body)
		assert.Equal(t, want[1], resp.text("provider"), resp.body)
		if token == key {
			assert.Equal(t, "api_key:"+key[4:16], resp.text("username"))
		}
	}

	assert.Equal(t, 403, a.send("POST", "/api/logout-all", key, nil).status)

	// A rule can refuse keys.
	people := a.createRole("people")
	a.allow(people, "api.content.post.list", "!$context.User().IsAPIKey()")
	a.allow(people, "api.content.post.create", "$context.User().IsAPIKey()")
	peopleKey, _ := a.createKey(people)
	assert.Equal(t, 403, a.send("GET", "/api/content/post", peopleKey, nil).status)
	assert.Equal(t, 200, a.send("POST", "/api/content/post", peopleKey, map[string]any{"title": "a"}).status)
}
