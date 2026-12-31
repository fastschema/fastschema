package plugins_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/plugins"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAsyncInit(t *testing.T) {
	defer plugins.SetAsyncInitTimeout(500 * time.Millisecond)()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.URL.Path) }))
	defer server.Close()

	for name, test := range map[string]struct{ init, err string }{
		"sync":                 {`() => { $db().Create($context(), 'role', { name: 'done' }); }`, ""},
		"sync throws":          {`() => { throw new Error('sync error'); }`, "sync error"},
		"sync returns a value": {`() => { $db().Create($context(), 'role', { name: 'done' }); return 5; }`, ""},
		"async":                {`async () => { await null; $db().Create($context(), 'role', { name: 'done' }); }`, ""},
		"timer":                {`async () => { await new Promise(r => setTimeout(r, 50)); $db().Create($context(), 'role', { name: 'done' }); }`, ""},
		"fetch": {`async () => {
			const [res] = await Promise.all([fetch('` + server.URL + `/done'), fetch('` + server.URL + `/other')]);
			$db().Create($context(), 'role', { name: (await res.text()).slice(1) });
		}`, ""},
		"rejects":        {`async () => { throw new Error('async error'); }`, "plugin test-plugin: Init: Error: async error"},
		"rejects later":  {`async () => { await null; throw new Error('async error'); }`, "plugin test-plugin: Init: Error: async error"},
		"fetch rejects":  {`async () => { await fetch('http://other.example'); }`, "APP_PLUGIN_FETCH_HOSTS"},
		"never settles":  {`async () => { await new Promise(() => {}); }`, "plugin test-plugin: Init: Error: the promise did not settle within 0.5 seconds"},
		"timer too long": {`async () => { await new Promise(r => setTimeout(r, 60000)); }`, "plugin test-plugin: Init: Error: the promise did not settle"},
	} {
		t.Run(name, func(t *testing.T) {
			app, plugin := newAccessPlugin(t, &fs.Config{
				PluginConfig: &fs.PluginConfig{FetchHosts: []string{"127.0.0.1:" + server.URL[len("http://127.0.0.1:"):]}},
			}, "const Init = "+test.init+"; export default { Init };")
			start := time.Now()
			err := plugin.Init()
			assert.Less(t, time.Since(start), 5*time.Second)
			if test.err != "" {
				require.ErrorContains(t, err, test.err)
				return
			}

			require.NoError(t, err)
			count, err := db.Builder[*entity.Entity](app.DB(), "role").Where(db.EQ("name", "done")).Count(t.Context())
			require.NoError(t, err)
			assert.Equal(t, 1, count)
		})
	}
}

// Config is not awaited, and its requests would run without a limit.
func TestFetchInConfig(t *testing.T) {
	_, plugin := newAccessPlugin(t, &fs.Config{PluginConfig: &fs.PluginConfig{FetchHosts: []string{"*"}}}, `
		let message;
		const Config = () => { message = fetch('http://site.local').then(() => 'sent', e => e.message); };
		const Init = async () => { throw new Error(await message); };
		export default { Config, Init };
	`)
	require.NoError(t, plugin.Config())
	assert.ErrorContains(t, plugin.Init(), "fetch can only be used in Init, hooks and resources")
}
