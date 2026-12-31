package plugins

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
)

// otherConfigs are the keys that a plugin with restricted files can still change, because
// they do not name a file or directory of the server. A new key belongs here or to
// fileConfigs.
var otherConfigs = strings.Fields(`
	app_name app_key brand_name brand_description brand_logo brand_favicon port base_url dash_url api_base_name dash_base_name
	auth_config mail_config role_permission_settings audit_config hide_resources_info max_request_body_size trusted_proxies
	websocket_origins max_websocket_connections cors_config shutdown_timeout disable_signal_handling plugin_timeout webhook_config
	mcp_config content_config
`)

func TestConfigsThatNameFiles(t *testing.T) {
	keys := []string{}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[fs.Config]()) {
		key, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		assert.NotEmpty(t, key, field.Name)
		keys = append(keys, key)
	}
	slices.Sort(keys)
	known := slices.Concat(protectedConfigs, fileConfigs, otherConfigs)
	slices.Sort(known)
	assert.Equal(t, known, slices.Compact(keys))
}
