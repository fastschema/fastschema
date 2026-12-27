package fastschema_test

import (
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWebhookConfig(t *testing.T) {
	for name, test := range map[string]struct {
		config  *fs.WebhookConfig
		env     map[string]string
		want    fs.WebhookConfig
		timeout time.Duration
		retain  time.Duration
		tries   int
		err     string
	}{
		"default": {timeout: 10 * time.Second, retain: 14 * 24 * time.Hour, tries: 10},
		"environment": {
			env: map[string]string{
				"WEBHOOK_ENABLED": "true", "WEBHOOK_TIMEOUT": "5",
				"WEBHOOK_MAX_ATTEMPTS": "3", "WEBHOOK_RETENTION_DAYS": "-1",
			},
			want:    fs.WebhookConfig{Enabled: true, Timeout: 5, MaxAttempts: 3, RetentionDays: -1},
			timeout: 5 * time.Second, tries: 3,
		},
		"config": {
			config:  &fs.WebhookConfig{Enabled: true, Timeout: 7, RetentionDays: 1},
			env:     map[string]string{"WEBHOOK_TIMEOUT": "5", "WEBHOOK_MAX_ATTEMPTS": "3"},
			want:    fs.WebhookConfig{Enabled: true, Timeout: 7, MaxAttempts: 3, RetentionDays: 1},
			timeout: 7 * time.Second, retain: 24 * time.Hour, tries: 3,
		},
		"off":      {env: map[string]string{"WEBHOOK_ENABLED": "yes"}, timeout: 10 * time.Second, retain: 14 * 24 * time.Hour, tries: 10},
		"timeout":  {env: map[string]string{"WEBHOOK_TIMEOUT": "301"}, err: "WEBHOOK_TIMEOUT"},
		"attempts": {config: &fs.WebhookConfig{MaxAttempts: -1}, err: "WEBHOOK_MAX_ATTEMPTS"},
	} {
		t.Run(name, func(t *testing.T) {
			clearEnvs(t)
			for key, value := range test.env {
				t.Setenv(key, value)
			}
			app, err := fastschema.New(&fs.Config{HideResourcesInfo: true, Dir: tempDir(t), WebhookConfig: test.config})
			if test.err != "" {
				require.ErrorContains(t, err, test.err)
				return
			}
			require.NoError(t, err)
			shutdownAfter(t, app)
			config := app.Config().WebhookConfig
			assert.Equal(t, test.want, *config)
			assert.Equal(t, test.want.Enabled, config.IsEnabled())
			assert.Equal(t, test.timeout, config.RequestTimeout())
			assert.Equal(t, test.retain, config.Retention())
			assert.Equal(t, test.tries, config.Attempts())
			assert.NotSame(t, config, config.Clone())
		})
	}
}
