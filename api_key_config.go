package fastschema

import (
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
)

// applyAPIKeyConfig completes the config of the API keys with the environment
// variables.
func (a *App) applyAPIKeyConfig() {
	if a.config.AuthConfig.APIKey == nil {
		a.config.AuthConfig.APIKey = &fs.APIKeyConfig{}
	}

	config := a.config.AuthConfig.APIKey
	if strings.ToLower(utils.Env("AUTH_API_KEY_DISABLED")) == "true" {
		config.Disabled = true
	}

	if days := utils.EnvInt("AUTH_API_KEY_MAX_LIFETIME"); days > 0 {
		config.MaxLifetime = days
	}
}
