package fs

import "fmt"

const (
	SchemaStoreFiles    = "files"
	SchemaStoreDatabase = "database"

	DefaultSchemaKeepVersions = 50
)

// SchemaConfig decides where the schemas are stored that are not part of the code.
type SchemaConfig struct {
	// Store is "files", the default, for the directory data/schemas, or "database" for a
	// table. With both, the other place has a copy.
	Store string `json:"store"`
	// KeepVersions is how many versions of the schemas the table has, with the current
	// one. The default is 50.
	KeepVersions int `json:"keep_versions"`
}

// InDatabase returns whether the database has the schemas.
func (c *SchemaConfig) InDatabase() bool {
	return c != nil && c.Store == SchemaStoreDatabase
}

// Clone returns a copy of the schema config.
func (c *SchemaConfig) Clone() *SchemaConfig {
	if c == nil {
		return nil
	}

	clone := *c
	return &clone
}

// Validate returns an error if a value cannot be used.
func (c *SchemaConfig) Validate() error {
	switch c.Store {
	case "", SchemaStoreFiles, SchemaStoreDatabase:
	default:
		return fmt.Errorf("schema_config.store (SCHEMA_STORE) must be files or database, not %q", c.Store)
	}
	if c.KeepVersions < 0 {
		return fmt.Errorf("schema_config.keep_versions (SCHEMA_KEEP_VERSIONS) must be at least 1, not %d", c.KeepVersions)
	}

	return nil
}

// Versions returns the number of versions to keep, or its default.
func (c *SchemaConfig) Versions() int {
	if c == nil || c.KeepVersions <= 0 {
		return DefaultSchemaKeepVersions
	}

	return c.KeepVersions
}
