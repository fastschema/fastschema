package fastschema

import (
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
)

// prepareWebhooks completes the config of the webhooks with the environment variables.
func (a *App) prepareWebhooks() error {
	if a.config.WebhookConfig == nil {
		a.config.WebhookConfig = &fs.WebhookConfig{}
	}

	config := a.config.WebhookConfig
	if strings.ToLower(utils.Env("WEBHOOK_ENABLED")) == "true" {
		config.Enabled = true
	}
	if config.Timeout == 0 {
		config.Timeout = utils.EnvInt("WEBHOOK_TIMEOUT")
	}
	if config.MaxAttempts == 0 {
		config.MaxAttempts = utils.EnvInt("WEBHOOK_MAX_ATTEMPTS")
	}
	if config.RetentionDays == 0 {
		config.RetentionDays = utils.EnvInt("WEBHOOK_RETENTION_DAYS")
	}

	return config.Validate()
}
