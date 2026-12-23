package restfulresolver_test

import (
	"io"
	"net/http/httptest"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContextIPBehindProxies(t *testing.T) {
	// The remote address of a test request is 0.0.0.0.
	const remote = "0.0.0.0"
	proxies := []string{remote, "10.0.0.0/8", "2001:db8::/32"}
	tests := []struct {
		name     string
		trusted  []string
		header   []string
		expected string
	}{
		{"no trusted proxies", nil, []string{"1.1.1.1"}, remote},
		{"request does not come from a trusted proxy", []string{"10.0.0.0/8"}, []string{"1.1.1.1"}, remote},
		{"no header", proxies, nil, remote},
		{"one proxy", proxies, []string{"1.1.1.1"}, "1.1.1.1"},
		{"address sent by the client", proxies, []string{"9.9.9.9, 1.1.1.1"}, "1.1.1.1"},
		{"address in a header of its own", proxies, []string{"9.9.9.9", "1.1.1.1"}, "1.1.1.1"},
		{"several proxies", proxies, []string{"9.9.9.9, 1.1.1.1, 10.1.1.1,2001:db8::1"}, "1.1.1.1"},
		{"only proxies", proxies, []string{"10.1.1.1"}, "10.1.1.1"},
		{"port", proxies, []string{"1.1.1.1:1234"}, "1.1.1.1"},
		{"IPv6", proxies, []string{"[2a00::1]:1234"}, "2a00::1"},
		{"mapped IPv4", proxies, []string{"::ffff:1.1.1.1"}, "1.1.1.1"},
		{"not an address", proxies, []string{"1.1.1.1, unknown"}, remote},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			trusted, err := restfulresolver.ParseTrustedProxies(tt.trusted)
			require.NoError(t, err)
			resources := fs.NewResourcesManager()
			resources.Add(fs.Get("ip", func(c fs.Context, _ any) (string, error) { return c.IP(), nil }))
			require.NoError(t, resources.Init())
			server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
				ResourceManager: resources,
				Logger:          logger.CreateMockLogger(),
				TrustedProxies:  trusted,
			}).Server()

			req := httptest.NewRequest("GET", "/ip", nil)
			for _, value := range tt.header {
				req.Header.Add("X-Forwarded-For", value)
			}
			resp, err := server.Test(req)
			require.NoError(t, err)
			defer func() { assert.NoError(t, resp.Body.Close()) }()
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.JSONEq(t, `{"data":"`+tt.expected+`"}`, string(body))
		})
	}

	_, err := restfulresolver.ParseTrustedProxies([]string{"proxy.local"})
	assert.ErrorContains(t, err, "invalid trusted proxy")
}
