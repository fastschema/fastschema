package fastschema_test

import (
	"fmt"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setAPIKeysDisabled(config *fs.Config) {
	config.AuthConfig.APIKey.Disabled = true
}

func newAPIKeyAppConfig(t *testing.T, auth string) string {
	t.Helper()
	app, err := newEnvApp(t, map[string]string{"AUTH": auth})
	require.NoError(t, err)
	config := app.Config().AuthConfig.APIKey
	return fmt.Sprintf("disabled=%v max_lifetime=%d", config.Disabled, config.MaxLifetime)
}

func TestAPIKeyConfig(t *testing.T) {
	for _, tt := range []struct {
		env         map[string]string
		disabled    bool
		maxLifetime int
	}{
		{nil, false, 365},
		{map[string]string{"AUTH_API_KEY_DISABLED": "true", "AUTH_API_KEY_MAX_LIFETIME": "30"}, true, 30},
		{map[string]string{"AUTH": `{"api_key":{"max_lifetime":60}}`}, false, 60},
		{map[string]string{"AUTH": `{"api_key":{"max_lifetime":60}}`, "AUTH_API_KEY_MAX_LIFETIME": "10"}, false, 10},
		{map[string]string{"AUTH_API_KEY_MAX_LIFETIME": "-1"}, false, 365},
	} {
		t.Run(fmt.Sprint(tt.env), func(t *testing.T) {
			app, err := newEnvApp(t, tt.env)
			require.NoError(t, err)
			config := app.Config().AuthConfig.APIKey
			assert.Equal(t, tt.disabled, config.Disabled)
			assert.Equal(t, tt.maxLifetime, config.GetMaxLifetime())
		})
	}
}
