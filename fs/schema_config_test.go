package fs

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSchemaConfig(t *testing.T) {
	var none *SchemaConfig
	assert.Nil(t, none.Clone())
	assert.False(t, none.InDatabase())
	assert.False(t, (&SchemaConfig{}).InDatabase(), "files are the default")
	assert.Equal(t, 50, (&SchemaConfig{}).Versions())
	assert.NoError(t, (&SchemaConfig{Store: SchemaStoreFiles}).Validate())

	config := &Config{SchemaConfig: &SchemaConfig{Store: SchemaStoreDatabase, KeepVersions: 3}}
	clone := config.Clone()
	assert.Equal(t, config.SchemaConfig, clone.SchemaConfig)
	assert.NotSame(t, config.SchemaConfig, clone.SchemaConfig)
	assert.True(t, clone.SchemaConfig.InDatabase())
	assert.Equal(t, 3, clone.SchemaConfig.Versions())

	assert.ErrorContains(t, (&SchemaConfig{Store: "db"}).Validate(), "SCHEMA_STORE")
	assert.ErrorContains(t, (&SchemaConfig{KeepVersions: -1}).Validate(), "SCHEMA_KEEP_VERSIONS")
}
