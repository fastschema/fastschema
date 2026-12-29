package fs_test

import (
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
)

func TestMCPConfig(t *testing.T) {
	var missing *fs.MCPConfig
	assert.Nil(t, missing.Clone())
	assert.False(t, missing.IsEnabled())
	assert.False(t, (&fs.MCPConfig{}).IsEnabled())

	config := &fs.Config{MCPConfig: &fs.MCPConfig{Enabled: true}}
	clone := config.Clone()
	assert.True(t, clone.MCPConfig.IsEnabled())
	clone.MCPConfig.Enabled = false
	assert.True(t, config.MCPConfig.IsEnabled())
}
