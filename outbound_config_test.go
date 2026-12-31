package fastschema_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/outbound"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOutboundConfig(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	request := func(app *fastschema.App) error {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		res, err := app.OutboundClient().Do(req, outbound.Options{})
		if err == nil {
			_ = res.Body.Close()
		}
		return err
	}

	t.Setenv("OUTBOUND_ALLOWED_NETWORKS", "")
	app, err := newEnvApp(t, nil)
	require.NoError(t, err)
	assert.Empty(t, app.Config().OutboundConfig.AllowedNetworks)
	require.ErrorIs(t, request(app), outbound.ErrAddressNotAllowed)

	app, err = newEnvApp(t, map[string]string{"OUTBOUND_ALLOWED_NETWORKS": " 10.0.0.0/8, 127.0.0.1 "})
	require.NoError(t, err)
	assert.Equal(t, []string{"10.0.0.0/8", "127.0.0.1"}, app.Config().OutboundConfig.AllowedNetworks)
	require.NoError(t, request(app))

	// The config of the program wins over the environment.
	app, err = fastschema.New(&fs.Config{Dir: t.TempDir(), HideResourcesInfo: true, OutboundConfig: &fs.OutboundConfig{}})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, app.Shutdown()) })
	require.ErrorIs(t, request(app), outbound.ErrAddressNotAllowed)

	_, err = newEnvApp(t, map[string]string{"OUTBOUND_ALLOWED_NETWORKS": "10.0.0.0/8,localhost"})
	assert.ErrorContains(t, err, `(OUTBOUND_ALLOWED_NETWORKS): invalid network "localhost"`)
}

func TestOutboundConfigClone(t *testing.T) {
	config := &fs.Config{OutboundConfig: &fs.OutboundConfig{AllowedNetworks: []string{"10.0.0.0/8"}}}
	clone := config.Clone()
	assert.Equal(t, config.OutboundConfig, clone.OutboundConfig)
	clone.OutboundConfig.AllowedNetworks[0] = "0.0.0.0/0"
	assert.Equal(t, "10.0.0.0/8", config.OutboundConfig.AllowedNetworks[0])
	assert.Nil(t, (&fs.Config{}).Clone().OutboundConfig)
}
