package fastschema_test

import (
	"net/http/httptest"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCORSConfig(t *testing.T) {
	setEnvs := func(t *testing.T, envs map[string]string) {
		clearEnvs(t)
		for _, name := range []string{
			"CORS_ALLOWED_ORIGINS", "CORS_ALLOW_CREDENTIALS", "CORS_ALLOWED_METHODS", "CORS_ALLOWED_HEADERS", "CORS_MAX_AGE",
		} {
			t.Setenv(name, envs[name])
		}
	}
	newApp := func(t *testing.T, config *fs.CORSConfig) (*fastschema.App, error) {
		app, err := fastschema.New(&fs.Config{Dir: t.TempDir(), HideResourcesInfo: true, CORSConfig: config})
		if err == nil {
			t.Cleanup(func() { assert.NoError(t, app.Shutdown()) })
		}
		return app, err
	}
	allowedOrigin := func(t *testing.T, app *fastschema.App, origin string) string {
		handler, err := app.HTTPAdaptor()
		require.NoError(t, err)
		req := httptest.NewRequest("GET", "/api/auth/methods", nil)
		req.Header.Set("Origin", origin)
		resp := httptest.NewRecorder()
		handler(resp, req)
		assert.Equal(t, 200, resp.Code)
		return resp.Header().Get("Access-Control-Allow-Origin")
	}

	t.Run("default", func(t *testing.T) {
		setEnvs(t, nil)
		app, err := newApp(t, nil)
		require.NoError(t, err)
		assert.Equal(t, "*", allowedOrigin(t, app, "https://a.example"))
	})

	t.Run("environment", func(t *testing.T) {
		setEnvs(t, map[string]string{
			"CORS_ALLOWED_ORIGINS": "https://a.example, https://*.b.example", "CORS_ALLOW_CREDENTIALS": "true",
			"CORS_ALLOWED_METHODS": "GET,POST", "CORS_ALLOWED_HEADERS": "Authorization", "CORS_MAX_AGE": "60",
		})
		app, err := newApp(t, nil)
		require.NoError(t, err)
		assert.Equal(t, &fs.CORSConfig{
			AllowedOrigins: []string{"https://a.example", "https://*.b.example"}, AllowCredentials: true,
			AllowedMethods: []string{"GET", "POST"}, AllowedHeaders: []string{"Authorization"}, MaxAge: 60,
		}, app.Config().CORSConfig)
		assert.Equal(t, "https://a.example", allowedOrigin(t, app, "https://a.example"))
		assert.Empty(t, allowedOrigin(t, app, "https://c.example"))
	})

	t.Run("config wins over the environment", func(t *testing.T) {
		setEnvs(t, map[string]string{"CORS_ALLOWED_ORIGINS": "https://a.example"})
		app, err := newApp(t, &fs.CORSConfig{AllowedOrigins: []string{"https://c.example"}})
		require.NoError(t, err)
		assert.Equal(t, "https://c.example", allowedOrigin(t, app, "https://c.example"))
	})

	t.Run("credentials for all origins", func(t *testing.T) {
		setEnvs(t, map[string]string{"CORS_ALLOWED_ORIGINS": "*", "CORS_ALLOW_CREDENTIALS": "true"})
		_, err := newApp(t, nil)
		assert.ErrorContains(t, err, "CORS_ALLOW_CREDENTIALS")
	})

	config := &fs.Config{CORSConfig: &fs.CORSConfig{AllowedOrigins: []string{"https://a.example"}, MaxAge: 5}}
	clone := config.Clone()
	assert.Equal(t, config.CORSConfig, clone.CORSConfig)
	clone.CORSConfig.AllowedOrigins[0] = "changed"
	assert.Equal(t, "https://a.example", config.CORSConfig.AllowedOrigins[0])
}
