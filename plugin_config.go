package fastschema

import (
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/plugins"
)

// preparePlugins completes the config of what plugins can use. It runs before the
// plugins, which keep their own copy.
func (a *App) preparePlugins() error {
	if a.config.PluginConfig == nil {
		a.config.PluginConfig = &fs.PluginConfig{
			FetchHosts:       splitCSVEnv("APP_PLUGIN_FETCH_HOSTS"),
			FetchTimeout:     utils.EnvInt("APP_PLUGIN_FETCH_TIMEOUT"),
			FetchMaxSize:     utils.EnvInt("APP_PLUGIN_FETCH_MAX_SIZE"),
			MaxExternalCalls: utils.EnvInt("APP_PLUGIN_MAX_EXTERNAL_CALLS"),
			Mail:             strings.ToLower(utils.Env("APP_PLUGIN_MAIL")) == "true",
			Secrets:          splitCSVEnv("APP_PLUGIN_SECRETS"),
		}
	}

	return plugins.ValidateConfig(a.config.PluginConfig)
}
