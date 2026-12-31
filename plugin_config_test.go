package fastschema_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPluginConfig(t *testing.T) {
	app, err := newEnvApp(t, nil)
	require.NoError(t, err)
	assert.Equal(t, &fs.PluginConfig{}, app.Config().PluginConfig)

	t.Setenv("PLUGIN_TEST_KEY", "hidden-value")
	app, err = newEnvApp(t, map[string]string{
		"APP_PLUGIN_FETCH_HOSTS": "api.example.com, *.example.org:8443", "APP_PLUGIN_FETCH_TIMEOUT": "3",
		"APP_PLUGIN_FETCH_MAX_SIZE": "1000", "APP_PLUGIN_MAX_EXTERNAL_CALLS": "7", "APP_PLUGIN_MAIL": "true", "APP_PLUGIN_SECRETS": "PLUGIN_TEST_KEY, OTHER_KEY",
	})
	require.NoError(t, err)
	assert.Equal(t, &fs.PluginConfig{
		FetchHosts: []string{"api.example.com", "*.example.org:8443"}, FetchTimeout: 3, FetchMaxSize: 1000, MaxExternalCalls: 7,
		Mail: true, Secrets: []string{"PLUGIN_TEST_KEY", "OTHER_KEY"},
	}, app.Config().PluginConfig)
	config, err := json.Marshal(app.Config())
	require.NoError(t, err)
	assert.NotContains(t, string(config), "hidden-value")

	for name, value := range map[string]string{
		"APP_PLUGIN_FETCH_HOSTS": "https://api.example.com", "APP_PLUGIN_SECRETS": "APP_KEY",
	} {
		t.Setenv(name, value)
		_, err = fastschema.New(&fs.Config{HideResourcesInfo: true, Dir: t.TempDir()})
		require.ErrorContains(t, err, name)
		t.Setenv(name, "")
	}
}

func TestPluginConfigClone(t *testing.T) {
	config := &fs.Config{PluginConfig: &fs.PluginConfig{
		FetchHosts: []string{"a.example"}, FetchTimeout: 1, FetchMaxSize: 2, Mail: true, Secrets: []string{"A_KEY"},
	}}
	clone := config.Clone()
	assert.Equal(t, config.PluginConfig, clone.PluginConfig)
	clone.PluginConfig.FetchHosts[0], clone.PluginConfig.Secrets[0] = "*", "B_KEY"
	assert.Equal(t, "a.example", config.PluginConfig.FetchHosts[0])
	assert.Equal(t, "A_KEY", config.PluginConfig.Secrets[0])
	assert.Nil(t, (&fs.Config{}).Clone().PluginConfig)
}

// The values of data/.env are read before the plugins, and a Config function that
// tries to get more access stops the start.
func TestPluginConfigOfRealApp(t *testing.T) {
	for script, expected := range map[string]string{
		`config.Set({ plugin_config: { mail: true } })`: "plugin_config can not be changed by a plugin",
		`$secret('APP_KEY')`:                            "APP_PLUGIN_SECRETS",
		`if ($secret('PLUGIN_FILE_KEY') !== 'from file') throw new Error('no value'); throw new Error('as expected')`: "as expected",
	} {
		clearEnvs(t)
		t.Setenv("PLUGIN_FILE_KEY", "")
		t.Setenv("APP_PLUGIN_SECRETS", "")
		require.NoError(t, os.Unsetenv("PLUGIN_FILE_KEY"))
		require.NoError(t, os.Unsetenv("APP_PLUGIN_SECRETS"))
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "data", "plugins", "test"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "data", ".env"), []byte("APP_PLUGIN_SECRETS=PLUGIN_FILE_KEY\nPLUGIN_FILE_KEY=from file\n"), 0600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "data", "plugins", "test", "plugin.js"),
			[]byte("const Config = config => { "+script+" };\nexport default { Config };"), 0600))
		_, err := fastschema.New(&fs.Config{HideResourcesInfo: true, Dir: dir})
		assert.ErrorContains(t, err, expected)
	}
}

// The variable also counts if the code of the app has a plugin config, because it only
// takes something away.
func TestPluginRestrictFiles(t *testing.T) {
	const script = `const Config = () => { if (std.loadFile('data/.env') !== null) throw new Error('not restricted'); };
		export default { Config };`
	for _, test := range []struct {
		value  string
		config *fs.PluginConfig
		want   bool
	}{
		{"", nil, false},
		{"false", nil, false},
		{"TRUE", nil, true},
		{"true", &fs.PluginConfig{Mail: true}, true},
		{"", &fs.PluginConfig{RestrictFiles: true}, true},
		{"false", &fs.PluginConfig{RestrictFiles: true}, true},
	} {
		clearEnvs(t)
		t.Setenv("APP_PLUGIN_RESTRICT_FILES", test.value)
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "data", "plugins", "test"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "data", ".env"), []byte("APP_NAME=files\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "data", "plugins", "test", "plugin.js"), []byte(script), 0o600))
		app, err := fastschema.New(&fs.Config{HideResourcesInfo: true, Dir: dir, PluginConfig: test.config})
		if !test.want {
			require.ErrorContains(t, err, "not restricted")
			continue
		}
		require.NoError(t, err)
		shutdownAfter(t, app)
		assert.True(t, app.Config().PluginConfig.RestrictFiles)
	}

	t.Setenv("APP_PLUGIN_RESTRICT_FILES", "ture")
	_, err := fastschema.New(&fs.Config{HideResourcesInfo: true, Dir: t.TempDir()})
	require.ErrorContains(t, err, "APP_PLUGIN_RESTRICT_FILES")
}

func TestPluginJobConfig(t *testing.T) {
	app, err := newEnvApp(t, nil)
	require.NoError(t, err)
	assert.True(t, app.Config().PluginConfig.JobsEnabled())

	app, err = newEnvApp(t, map[string]string{"APP_PLUGIN_JOBS": "FALSE", "APP_PLUGIN_MAX_JOBS": "2"})
	require.NoError(t, err)
	assert.False(t, app.Config().PluginConfig.JobsEnabled())
	assert.Equal(t, 2, app.Config().PluginConfig.MaxJobs)

	// The variables are for one instance, so they also count if the code of the app
	// permits something. A value in the code wins.
	on := true
	for _, test := range []struct {
		config  *fs.PluginConfig
		enabled bool
	}{{&fs.PluginConfig{Mail: true}, false}, {&fs.PluginConfig{Jobs: &on}, true}} {
		app, err := fastschema.New(&fs.Config{HideResourcesInfo: true, Dir: t.TempDir(), PluginConfig: test.config})
		require.NoError(t, err)
		shutdownAfter(t, app)
		assert.Equal(t, test.enabled, app.Config().PluginConfig.JobsEnabled())
		assert.Equal(t, 2, app.Config().PluginConfig.MaxJobs)
	}

	clone := (&fs.PluginConfig{Jobs: &on, MaxJobs: 3}).Clone()
	assert.Equal(t, 3, clone.MaxJobs)
	*clone.Jobs = false
	assert.True(t, on)

	t.Setenv("APP_PLUGIN_JOBS", "flase")
	_, err = fastschema.New(&fs.Config{HideResourcesInfo: true, Dir: t.TempDir()})
	require.ErrorContains(t, err, "APP_PLUGIN_JOBS")
}
