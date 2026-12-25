package fastschema_test

import (
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPluginTimeoutConfig(t *testing.T) {
	t.Setenv("APP_PLUGIN_TIMEOUT", "30")

	for configured, expected := range map[int]int{0: 30, 5: 5, -1: -1} {
		app, err := fastschema.New(&fs.Config{Dir: t.TempDir(), HideResourcesInfo: true, PluginTimeout: configured})
		require.NoError(t, err)
		t.Cleanup(func() { _ = app.Shutdown() })
		assert.Equal(t, expected, app.Config().PluginTimeout)
		assert.Equal(t, expected, app.Config().Clone().PluginTimeout)
	}
}
