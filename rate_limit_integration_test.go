package fastschema_test

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRateLimitConfig(t *testing.T) {
	tests := []struct {
		name       string
		env        map[string]string
		config     fs.Config
		ipAttempts int
		status     int
	}{
		{"default", nil, fs.Config{}, 0, 429},
		{"trusted proxies", map[string]string{"APP_TRUSTED_PROXIES": "10.0.0.0/8, 192.168.1.1"}, fs.Config{}, 50, 429},
		{"trusted proxies in the config", nil, fs.Config{TrustedProxies: []string{"10.0.0.0/8"}}, 50, 429},
		{"IP limit turned off", map[string]string{
			"APP_TRUSTED_PROXIES":         "10.0.0.0/8",
			"AUTH_RATE_LIMIT_IP_ATTEMPTS": "-1",
		}, fs.Config{}, -1, 429},
		{"disabled", map[string]string{"AUTH_RATE_LIMIT_DISABLED": "true"}, fs.Config{}, 0, 422},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnvs(t)
			for _, name := range []string{"APP_TRUSTED_PROXIES", "AUTH_RATE_LIMIT_IP_ATTEMPTS", "AUTH_RATE_LIMIT_DISABLED"} {
				t.Setenv(name, tt.env[name])
			}
			tt.config.HideResourcesInfo = true
			tt.config.Dir = t.TempDir()
			app, err := fastschema.New(&tt.config)
			require.NoError(t, err)
			shutdownAfter(t, app)
			assert.Equal(t, tt.ipAttempts, app.Config().AuthConfig.RateLimit.IPAttempts)

			require.NoError(t, app.Resources().Init())
			server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
				ResourceManager: app.Resources(),
				Logger:          logger.CreateMockLogger(true),
			}).Server()
			login := func() int {
				req := httptest.NewRequest("POST", "/api/auth/local/login", strings.NewReader(`{"login":"nobody","password":"wrong"}`))
				req.Header.Set("Content-Type", "application/json")
				resp, err := server.Test(req, -1)
				require.NoError(t, err)
				defer func() { assert.NoError(t, resp.Body.Close()) }()
				return resp.StatusCode
			}
			var started time.Time // of the last attempt that did not have to wait
			for range 5 {
				started = time.Now()
				assert.Equal(t, 422, login())
			}

			next := time.Now()
			status := login()
			// The wait begins with the attempt before. On a busy machine a login can take
			// longer than the first wait of a second, then the next wait is twice as long.
			for wait := time.Second; tt.status == 429 && status == 422 && wait < time.Minute; wait *= 2 {
				require.GreaterOrEqual(t, time.Since(started), wait, "an attempt was accepted too early")
				started, next = next, time.Now()
				status = login()
			}
			assert.Equal(t, tt.status, status)
		})
	}

	t.Run("invalid trusted proxy", func(t *testing.T) {
		clearEnvs(t)
		_, err := fastschema.New(&fs.Config{Dir: t.TempDir(), TrustedProxies: []string{"proxy.local"}})
		assert.ErrorContains(t, err, "invalid trusted proxy")
	})
}
