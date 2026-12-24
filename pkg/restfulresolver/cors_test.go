package restfulresolver_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	defaultCORSMethods = "GET, POST, PUT, PATCH, DELETE, OPTIONS"
	defaultCORSHeaders = "Accept, Content-Type, Content-Length, Accept-Encoding, X-CSRF-Token, Authorization, X-Auth-Token, Range"
)

func corsResponse(t *testing.T, config *fs.CORSConfig, method, origin string) http.Header {
	t.Helper()
	cors, err := restfulresolver.ParseCORS(config)
	require.NoError(t, err)
	resources := fs.NewResourcesManager()
	resources.Add(fs.Get("test", func(c fs.Context, _ any) (string, error) { return "ok", nil }, &fs.Meta{Public: true}))
	require.NoError(t, resources.Init())
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources, Logger: logger.CreateMockLogger(true), CORS: cors,
	}).Server()

	req := httptest.NewRequest(method, "/test", nil)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := server.Test(req)
	require.NoError(t, err)
	defer closeResponse(t, resp)
	assert.Equal(t, 200, resp.StatusCode)
	return resp.Header
}

func TestCORSDefault(t *testing.T) {
	for _, config := range []*fs.CORSConfig{nil, {}, {AllowedOrigins: []string{"*"}}} {
		for _, method := range []string{"GET", "OPTIONS"} {
			for _, origin := range []string{"", "https://x.example", "null"} {
				header := corsResponse(t, config, method, origin)
				assert.Equal(t, "*", header.Get("Access-Control-Allow-Origin"))
				assert.Equal(t, defaultCORSMethods, header.Get("Access-Control-Allow-Methods"))
				assert.Equal(t, defaultCORSHeaders, header.Get("Access-Control-Allow-Headers"))
				assert.NotContains(t, header, "Access-Control-Allow-Credentials")
				assert.NotContains(t, header, "Access-Control-Max-Age")
				assert.NotContains(t, header, "Vary")
			}
		}
	}
}

func TestCORSAllowedOrigins(t *testing.T) {
	config := &fs.CORSConfig{
		AllowedOrigins: []string{
			"https://app.example.com/", "https://*.Example.org", "http://localhost:3000", "https://*.example.net:8443",
		},
		AllowCredentials: true,
	}
	for origin, allowed := range map[string]bool{
		"https://app.example.com":        true,
		"HTTPS://APP.example.com":        true,
		"https://app.example.com:443":    true,
		"https://app.example.com:8443":   false,
		"http://app.example.com":         false,
		"https://other.example.com":      false,
		"https://app.example.com.evil":   false,
		"https://a.example.org":          true,
		"https://a.b.example.org":        true,
		"https://example.org":            false,
		"https://.example.org":           false,
		"https://evil-example.org":       false,
		"https://a.example.org.evil.com": false,
		"https://a.example.org:8443":     false,
		"http://a.example.org":           false,
		"http://localhost:3000":          true,
		"http://localhost:3001":          false,
		"https://a.example.net:8443":     true,
		"https://a.example.net":          false,
		"null":                           false,
		"":                               false,
	} {
		for _, method := range []string{"GET", "OPTIONS"} {
			t.Run(method+" "+origin, func(t *testing.T) {
				header := corsResponse(t, config, method, origin)
				assert.Equal(t, "Origin", header.Get("Vary"))
				if !allowed {
					for name := range header {
						assert.NotContains(t, name, "Access-Control-")
					}
					return
				}
				assert.Equal(t, origin, header.Get("Access-Control-Allow-Origin"))
				assert.Equal(t, "true", header.Get("Access-Control-Allow-Credentials"))
				assert.Equal(t, defaultCORSMethods, header.Get("Access-Control-Allow-Methods"))
			})
		}
	}

	config.AllowCredentials = false
	header := corsResponse(t, config, "GET", "https://app.example.com")
	assert.Equal(t, "https://app.example.com", header.Get("Access-Control-Allow-Origin"))
	assert.NotContains(t, header, "Access-Control-Allow-Credentials")
}

func TestCORSOptions(t *testing.T) {
	header := corsResponse(t, &fs.CORSConfig{
		AllowedMethods: []string{"GET", "POST"}, AllowedHeaders: []string{"Authorization", "X-Tenant"}, MaxAge: 600,
	}, "OPTIONS", "https://x.example")
	assert.Equal(t, "*", header.Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "GET, POST", header.Get("Access-Control-Allow-Methods"))
	assert.Equal(t, "Authorization, X-Tenant", header.Get("Access-Control-Allow-Headers"))
	assert.Equal(t, "600", header.Get("Access-Control-Max-Age"))
}

func TestParseCORSErrors(t *testing.T) {
	for _, origin := range []string{
		"app.example.com", "https://", "null", "", "https://*", "https://*example.com", "https://a.*.example.com",
		"https://*.*.example.com", "https://*.", "https://app.example.com/path", "https://user@app.example.com",
	} {
		_, err := restfulresolver.ParseCORS(&fs.CORSConfig{AllowedOrigins: []string{origin}})
		assert.ErrorContains(t, err, "invalid CORS origin", origin)
	}

	for _, origins := range [][]string{nil, {"*"}, {"https://app.example.com", "*"}} {
		_, err := restfulresolver.ParseCORS(&fs.CORSConfig{AllowedOrigins: origins, AllowCredentials: true})
		assert.ErrorContains(t, err, "credentials")
	}
}
