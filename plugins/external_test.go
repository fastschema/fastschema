package plugins_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/plugins"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const externalPlugin = `
const wait = async base => { await Promise.all([fetch(base + '/wait'), fetch(base + '/wait')]); return 'done'; };
const quick = async base => (await fetch(base)).status;
const failing = async base => { await fetch(base); throw new Error('own error'); };
const mail = () => { $mailer().Send({ to: 'a@site.local', subject: 's', body: 'b' }); };
const local = () => 'local';
const create = async base => {
	await fetch(base);
	$db().Create($context(), 'role', { name: base });
	return 'created';
};
const hook = async (ctx, schema, data) => { await fetch(data.Get('name')); };
const Config = config => { config.OnPreDBCreate(hook); };
export default { Config, wait, quick, failing, mail, local, create, hook };
`

// waitingAPI answers requests to /wait when release is called.
func waitingAPI(t *testing.T) (url string, waiting chan struct{}, release func()) {
	stop := make(chan struct{})
	waiting = make(chan struct{}, 100)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/wait" {
			waiting <- struct{}{}
			<-stop
		}
	}))
	release = sync.OnceFunc(func() { close(stop) })
	t.Cleanup(func() {
		release()
		server.Close()
	})

	return server.URL, waiting, release
}

func externalConfig(limit int) *fs.Config {
	config := mailConfig("127.0.0.1", 1)
	config.PluginConfig = &fs.PluginConfig{FetchHosts: []string{"*"}, Mail: true, MaxExternalCalls: limit}

	return config
}

func TestExternalCallsAreLimited(t *testing.T) {
	url, waiting, release := waitingAPI(t)
	app, _ := newAccessPlugin(t, externalConfig(2), externalPlugin)
	dir := filepath.Join(app.Dir(), "data", "plugins")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "other"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "other", "plugin.js"), []byte(externalPlugin), 0600))
	manager, err := plugins.NewManager(&failingMailApp{App: app, err: errors.New("refused")}, dir, nil)
	require.NoError(t, err)
	first, _ := manager.Get("test-plugin")
	other, _ := manager.Get("other")

	// The places are for all plugins, and a call only needs one for all its requests.
	var wg sync.WaitGroup
	for _, plugin := range []*plugins.Plugin{first, other} {
		wg.Go(func() {
			result, err := plugin.InvokeJsFunc("wait", url)
			assert.NoError(t, err)
			assert.Equal(t, "done", result)
		})
	}
	for range 4 {
		select {
		case <-waiting:
		case <-time.After(10 * time.Second):
			t.Fatal("the requests did not arrive")
		}
	}

	for _, plugin := range []*plugins.Plugin{first, other} {
		for _, name := range []string{"quick", "mail"} {
			start := time.Now()
			_, err := plugin.InvokeJsFunc(name, url)
			assert.ErrorContains(t, err, "APP_PLUGIN_MAX_EXTERNAL_CALLS", name)
			assert.Less(t, time.Since(start), 3*time.Second)
		}
		result, err := plugin.InvokeJsFunc("local")
		require.NoError(t, err)
		assert.Equal(t, "local", result)
	}

	release()
	wg.Wait()
	// The places are free again, also after calls that failed.
	for range 5 {
		_, err = other.InvokeJsFunc("failing", url)
		require.ErrorContains(t, err, "own error")
		_, err = first.InvokeJsFunc("mail")
		require.ErrorContains(t, err, "could not be sent")
	}
	result, err := first.InvokeJsFunc("quick", url)
	require.NoError(t, err)
	assert.EqualValues(t, 200, result)
}

// The hook needs a place while the call that triggers it has one.
func TestExternalCallInHookDoesNotWait(t *testing.T) {
	for limit, expected := range map[int]string{1: "APP_PLUGIN_MAX_EXTERNAL_CALLS", 2: ""} {
		url, _, _ := waitingAPI(t)
		_, plugin := newAccessPlugin(t, externalConfig(limit), externalPlugin)
		require.NoError(t, plugin.Config())
		start := time.Now()
		result, err := plugin.InvokeJsFunc("create", url)
		assert.Less(t, time.Since(start), 5*time.Second)
		if expected != "" {
			assert.ErrorContains(t, err, expected)
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, "created", result)
	}
}

func TestExternalCallsAreFreeAfterTimeout(t *testing.T) {
	url, _, _ := waitingAPI(t)
	config := externalConfig(1)
	config.PluginTimeout = 1
	_, plugin := newAccessPlugin(t, config, externalPlugin)
	_, err := plugin.InvokeJsFunc("wait", url)
	require.Error(t, err)
	_, err = plugin.InvokeJsFunc("quick", url)
	require.NoError(t, err)
}

func TestDefaultOfExternalCalls(t *testing.T) {
	for value, expected := range map[int]int{0: 50, -1: 50, 7: 7} {
		_, plugin := newAccessPlugin(t, externalConfig(value), externalPlugin)
		assert.Equal(t, expected, plugin.MaxExternalCalls())
	}
}
