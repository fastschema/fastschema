package fs

import (
	"errors"
	"time"
)

const (
	DefaultWebhookTimeout       = 10 // seconds
	DefaultWebhookMaxAttempts   = 10
	DefaultWebhookRetentionDays = 14

	maxWebhookTimeout = 300
)

// WebhookConfig controls the webhooks, which tell other servers about changes of the
// content. They are off by default.
type WebhookConfig struct {
	Enabled bool `json:"enabled"`
	// Timeout is how many seconds a receiver has to answer. The default is 10, the
	// maximum 300.
	Timeout int `json:"timeout"`
	// MaxAttempts is how often a message is sent until it counts as failed. The default
	// is 10, which are spread over about a day.
	MaxAttempts int `json:"max_attempts"`
	// RetentionDays is how long finished deliveries are kept. The default is 14, a
	// negative value keeps them forever.
	RetentionDays int `json:"retention_days"`
}

// IsEnabled returns whether the webhooks are turned on.
func (c *WebhookConfig) IsEnabled() bool {
	return c != nil && c.Enabled
}

// Clone returns a copy of the webhook config.
func (c *WebhookConfig) Clone() *WebhookConfig {
	if c == nil {
		return nil
	}

	clone := *c
	return &clone
}

// Validate returns an error if a value cannot be used.
func (c *WebhookConfig) Validate() error {
	if c.Timeout < 0 || c.Timeout > maxWebhookTimeout {
		return errors.New("webhook_config.timeout (WEBHOOK_TIMEOUT) must be between 1 and 300 seconds")
	}
	if c.MaxAttempts < 0 {
		return errors.New("webhook_config.max_attempts (WEBHOOK_MAX_ATTEMPTS) must not be negative")
	}

	return nil
}

// RequestTimeout returns the timeout, or its default.
func (c *WebhookConfig) RequestTimeout() time.Duration {
	if c == nil || c.Timeout <= 0 {
		return DefaultWebhookTimeout * time.Second
	}

	return time.Duration(c.Timeout) * time.Second
}

// Attempts returns the maximum number of attempts, or its default.
func (c *WebhookConfig) Attempts() int {
	if c == nil || c.MaxAttempts <= 0 {
		return DefaultWebhookMaxAttempts
	}

	return c.MaxAttempts
}

// Retention returns how long finished deliveries are kept, 0 for forever.
func (c *WebhookConfig) Retention() time.Duration {
	days := DefaultWebhookRetentionDays
	if c != nil && c.RetentionDays != 0 {
		days = max(c.RetentionDays, 0)
	}

	return time.Duration(days) * 24 * time.Hour
}
