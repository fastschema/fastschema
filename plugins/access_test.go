package plugins_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/plugins"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newAccessPlugin creates a plugin of an app with the given config. The functions of
// the plugin can reach servers on 127.0.0.1.
func newAccessPlugin(t testing.TB, config *fs.Config, script string) (*fastschema.App, *plugins.Plugin) {
	config.Dir = t.TempDir()
	config.HideResourcesInfo = true
	// Databases in memory with the same name are the same database.
	config.DBConfig = &db.Config{Driver: "sqlite", Name: ":memory:_" + utils.RandomString(10)}
	if config.OutboundConfig == nil {
		config.OutboundConfig = &fs.OutboundConfig{AllowedNetworks: []string{"127.0.0.1"}}
	}
	app, err := fastschema.New(config)
	require.NoError(t, err)
	t.Cleanup(func() { _ = app.Shutdown() })

	dir := filepath.Join(app.Dir(), "data", "plugins", "test-plugin")
	require.NoError(t, os.MkdirAll(dir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.js"), []byte(script), 0600))
	plugin, err := plugins.NewPlugin(app, "data/plugins/test-plugin", nil, nil)
	require.NoError(t, err)

	return app, plugin
}

func TestValidateConfig(t *testing.T) {
	valid := &fs.PluginConfig{
		FetchHosts: []string{
			"api.example.com", "*.example.com", "API.example.com:8443", "*", "*:8443", "localhost", "bücher.example",
			"10.0.0.1", "10.0.0.1:80", "[::1]", "[::1]:8080",
		},
		Secrets: []string{"STRIPE_KEY", "stripe_key", "_KEY2", "MAILCHIMP_KEY", "DBX_KEY", "STORE_KEY"},
	}
	require.NoError(t, plugins.ValidateConfig(valid))
	require.NoError(t, plugins.ValidateConfig(nil))

	for _, host := range []string{
		"", "https://api.example.com", "api.example.com/path", "user@api.example.com", "api.example.com:0", "api.example.com:",
		"api.example.com:99999", "api.example.com:x", "api.*.com", "*example.com", "*.", "**", "::1", "a b", "?", ".example.com",
	} {
		err := plugins.ValidateConfig(&fs.PluginConfig{FetchHosts: []string{host}})
		assert.ErrorContains(t, err, "APP_PLUGIN_FETCH_HOSTS", host)
	}

	for _, name := range []string{
		"", "*", "A B", "A=B", "1A", "APP_KEY", "app_key", "App_Key", "APP_ANYTHING", "DB_PASS", "AUTH", "AUTH_ADMIN_EMAILS", "MAIL",
		"MAIL_RECOVERY_BODY", "STORAGE", "AUDIT", "FASTSCHEMA_MAIL", "FASTSCHEMA_ANYTHING", "LOG_LEVEL", "CORS_MAX_AGE",
		"MAX_REQUEST_BODY_SIZE", "ROLE_PERMISSION_SETTINGS", "OUTBOUND_ALLOWED_NETWORKS",
		"WEBHOOK_ENABLED", "webhook_timeout", "SCHEMA_STORE", "schema_keep_versions",
		"PGPASSWORD", "PGSSLROOTCERT", "pgservice", "STORAGE_LINK_LIFETIME", "STORAGE_KEY",
	} {
		err := plugins.ValidateConfig(&fs.PluginConfig{Secrets: []string{"STRIPE_KEY", name}})
		assert.ErrorContains(t, err, "APP_PLUGIN_SECRETS", name)
	}
}

const secretPlugin = `
const read = name => $secret(name);
const type = name => typeof $secret(name);
const Config = config => { globalThis.fromConfig = $secret('PLUGIN_TEST_KEY'); };
const Init = () => {
	if ($secret('PLUGIN_TEST_KEY') !== 'value' || globalThis.fromConfig !== 'value') throw new Error('no secret');
};
export default { Config, Init, read, type };
`

func TestSecret(t *testing.T) {
	t.Setenv("PLUGIN_TEST_KEY", "value")
	t.Setenv("PLUGIN_TEST_EMPTY", "")
	t.Setenv("PLUGIN_TEST_OTHER", "hidden")
	app, plugin := newAccessPlugin(t, &fs.Config{PluginConfig: &fs.PluginConfig{
		Secrets: []string{"PLUGIN_TEST_KEY", "PLUGIN_TEST_EMPTY", "PLUGIN_TEST_MISSING"},
	}}, secretPlugin)
	require.NoError(t, plugin.Config())
	require.NoError(t, plugin.Init())

	value, err := plugin.InvokeJsFunc("read", "PLUGIN_TEST_KEY")
	require.NoError(t, err)
	assert.Equal(t, "value", value)
	value, err = plugin.InvokeJsFunc("read", "PLUGIN_TEST_EMPTY")
	require.NoError(t, err)
	assert.Empty(t, value)
	value, err = plugin.InvokeJsFunc("type", "PLUGIN_TEST_MISSING")
	require.NoError(t, err)
	assert.Equal(t, "undefined", value)

	for _, name := range []string{"PLUGIN_TEST_OTHER", "APP_KEY", "plugin_test_key", "", "toString"} {
		_, err = plugin.InvokeJsFunc("read", name)
		require.ErrorContains(t, err, "APP_PLUGIN_SECRETS", name)
		assert.NotContains(t, err.Error(), "hidden")
	}

	_, plugin = newAccessPlugin(t, &fs.Config{}, secretPlugin)
	_, err = plugin.InvokeJsFunc("read", "PLUGIN_TEST_KEY")
	require.ErrorContains(t, err, "APP_PLUGIN_SECRETS")
	assert.Equal(t, []string{"PLUGIN_TEST_KEY", "PLUGIN_TEST_EMPTY", "PLUGIN_TEST_MISSING"}, app.Config().PluginConfig.Secrets)
}

// A plugin gets the config of the app in its Config function, and must not give
// itself more access with it.
func TestPluginCanNotWidenItsAccess(t *testing.T) {
	t.Setenv("PLUGIN_TEST_KEY", "hidden")
	for _, key := range []string{"plugin_config", "outbound_config", "PLUGIN_CONFIG", "PluginConfig", "Outbound_Config", "OutboundConfig"} {
		t.Run(key, func(t *testing.T) {
			app, plugin := newAccessPlugin(t, &fs.Config{PluginConfig: &fs.PluginConfig{}}, `
				const Config = config => config.Set({ app_name: 'changed', `+key+`: {
					mail: true, secrets: ['PLUGIN_TEST_KEY'], fetch_hosts: ['*'], allowed_networks: ['0.0.0.0/0'],
				} });
				const read = () => $secret('PLUGIN_TEST_KEY');
				const mail = () => $mailer().Send({ to: 'a@site.local', subject: 's', body: 'b' });
				const get = () => fetch('http://10.0.0.1/');
				export default { Config, read, mail, get };
			`)
			before := app.Config().Clone()
			_ = plugin.Config()
			assert.Equal(t, before.PluginConfig, app.Config().PluginConfig)
			assert.Equal(t, before.OutboundConfig, app.Config().OutboundConfig)

			for name, setting := range map[string]string{
				"read": "APP_PLUGIN_SECRETS", "mail": "APP_PLUGIN_MAIL", "get": "APP_PLUGIN_FETCH_HOSTS",
			} {
				_, err := plugin.InvokeJsFunc(name)
				assert.ErrorContains(t, err, setting)
			}
		})
	}

	_, plugin := newAccessPlugin(t, &fs.Config{}, `
		const Config = config => config.Set({ plugin_config: { mail: true } });
		export default { Config };
	`)
	assert.ErrorContains(t, plugin.Config(), "plugin_config can not be changed by a plugin")
}

// Even a change of the config that does not go through Set has no effect after the
// plugins were loaded.
func TestAccessIsReadBeforePluginsRun(t *testing.T) {
	t.Setenv("PLUGIN_TEST_KEY", "hidden")
	app, plugin := newAccessPlugin(t, &fs.Config{PluginConfig: &fs.PluginConfig{}}, secretPlugin)
	app.Config().PluginConfig.Secrets = []string{"PLUGIN_TEST_KEY"}
	_, err := plugin.InvokeJsFunc("read", "PLUGIN_TEST_KEY")
	assert.ErrorContains(t, err, "APP_PLUGIN_SECRETS")
}

// The values that a plugin receives from Go must not lead to the config, to the mail
// client or to the permitted values. __go_value, an empty
// object, and proxyId, a random number, belong to qjs.
func TestGlobalsDoNotExposeMore(t *testing.T) {
	t.Setenv("PLUGIN_TEST_KEY", "hidden-value")
	_, plugin := newAccessPlugin(t, &fs.Config{
		PluginConfig: &fs.PluginConfig{Mail: true, Secrets: []string{"PLUGIN_TEST_KEY"}, FetchHosts: []string{"*"}},
		MailConfig: &fs.MailConfig{SenderMail: "app@site.local", Clients: []fs.Map{{
			"name": "smtp", "driver": "smtp", "host": "127.0.0.1", "password": "hidden-value",
		}}},
	}, `
		const names = value => {
			const found = [];
			for (let object = value; object && object !== Object.prototype; object = Object.getPrototypeOf(object)) {
				found.push(...Object.getOwnPropertyNames(object));
			}
			return found.filter(name => !(name in Object.prototype) && name !== '__go_value').sort();
		};
		let configNames;
		const Config = config => { configNames = names(config).filter(name => !name.startsWith('On')); };
		const Init = () => { if (configNames.join() !== 'AddJob,AddSchemas,Set') throw new Error(configNames.join()); };
		const inspect = () => ({
			mailer: names($mailer()),
			context: names($context()),
			globals: Object.getOwnPropertyNames(globalThis).filter(name => /fetch|mail|secret|native|abort/i.test(name)).sort(),
		});
		export default { Config, Init, inspect };
	`)
	require.NoError(t, plugin.Config())
	require.NoError(t, plugin.Init())
	result, err := plugin.InvokeJsFunc("inspect")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"mailer":  []any{"Send"},
		"context": []any{"proxyId"},
		"globals": []any{"$mailer", "$secret", "AbortController", "AbortSignal", "fetch"},
	}, result)
}
