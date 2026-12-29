package fastschema

import (
	"fmt"
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/plugins"
	jobservice "github.com/fastschema/fastschema/services/job"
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

	if err := applyPluginJobEnv(a.config.PluginConfig); err != nil {
		return err
	}

	// The variable can only take something away, so it also completes a config from the
	// code of the app.
	restrict, err := pluginEnvBool("APP_PLUGIN_RESTRICT_FILES", false)
	if err != nil {
		return err
	}
	a.config.PluginConfig.RestrictFiles = a.config.PluginConfig.RestrictFiles || restrict

	return plugins.ValidateConfig(a.config.PluginConfig)
}

// applyPluginJobEnv also completes a config from the code of the app, because the
// variables are for one of several instances with the same code.
func applyPluginJobEnv(config *fs.PluginConfig) error {
	if config.Jobs == nil {
		jobs, err := pluginEnvBool("APP_PLUGIN_JOBS", true)
		if err != nil {
			return err
		}
		if !jobs {
			config.Jobs = &jobs
		}
	}
	if config.MaxJobs == 0 {
		config.MaxJobs = utils.EnvInt("APP_PLUGIN_MAX_JOBS")
	}

	return nil
}

func pluginEnvBool(name string, empty bool) (bool, error) {
	switch value := strings.ToLower(strings.TrimSpace(utils.Env(name))); value {
	case "":
		return empty, nil
	case "true", "false":
		return value == "true", nil
	default:
		return false, fmt.Errorf("%s must be true or false, not %q", name, value)
	}
}

// configureJobs passes the jobs of the plugins to the service that runs them.
func (a *App) configureJobs() {
	jobs := []jobservice.Job{}
	for _, job := range a.pluginsManager.Jobs() {
		jobs = append(jobs, job)
	}

	a.services.Job().Configure(jobs, jobservice.Options{
		Disabled: !a.pluginsManager.JobsEnabled(), MaxJobs: a.pluginsManager.MaxJobs(),
	})
}
