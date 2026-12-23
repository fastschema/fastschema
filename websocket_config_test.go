package fastschema_test

import (
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWebSocketConfig(t *testing.T) {
	setEnvs := func(t *testing.T, origins, limit string) {
		clearEnvs(t)
		t.Setenv("APP_WEBSOCKET_ORIGINS", origins)
		t.Setenv("APP_MAX_WEBSOCKET_CONNECTIONS", limit)
	}

	setEnvs(t, "https://a.example, https://b.example", "7")
	app, err := fastschema.New(&fs.Config{Dir: t.TempDir(), HideResourcesInfo: true})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, app.Shutdown()) })
	assert.Equal(t, []string{"https://a.example", "https://b.example"}, app.Config().WebSocketOrigins)
	assert.Equal(t, 7, app.Config().MaxWebSocketConnections)

	config := &fs.Config{WebSocketOrigins: []string{"https://c.example"}, MaxWebSocketConnections: -1}
	assert.Equal(t, config.WebSocketOrigins, config.Clone().WebSocketOrigins)
	assert.Equal(t, -1, config.Clone().MaxWebSocketConnections)

	setEnvs(t, "c.example", "")
	_, err = fastschema.New(&fs.Config{Dir: t.TempDir(), HideResourcesInfo: true})
	assert.ErrorContains(t, err, "invalid websocket origin")
}
