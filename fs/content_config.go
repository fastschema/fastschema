package fs

import "fmt"

const (
	DefaultContentVersionsKeep   = 30
	DefaultContentVersionMaxSize = 2 << 20
)

// ContentConfig has the limits for the versions of records. Only schemas with the setting
// versions have them.
type ContentConfig struct {
	// VersionsKeep is how many versions of a record are kept, with the current one, if its
	// schema does not say it. The default is 30.
	VersionsKeep int `json:"versions_keep"`
	// VersionsMaxAge is after how many days a version is deleted. The newest one of a record
	// always stays. The default is 0, which means no limit.
	VersionsMaxAge int `json:"versions_max_age"`
	// VersionMaxSize is how many bytes the data of a version can have. A larger one is stored
	// without its data. The default is 2 MiB.
	VersionMaxSize int `json:"version_max_size"`
}

// Clone returns a copy of the content config.
func (c *ContentConfig) Clone() *ContentConfig {
	if c == nil {
		return nil
	}

	clone := *c
	return &clone
}

// Validate returns an error if a value cannot be used.
func (c *ContentConfig) Validate() error {
	for _, value := range []struct {
		name  string
		value int
	}{
		{"versions_keep (CONTENT_VERSIONS_KEEP)", c.VersionsKeep},
		{"versions_max_age (CONTENT_VERSIONS_MAX_AGE)", c.VersionsMaxAge},
		{"version_max_size (CONTENT_VERSION_MAX_SIZE)", c.VersionMaxSize},
	} {
		if value.value < 0 {
			return fmt.Errorf("content_config.%s must not be negative, it is %d", value.name, value.value)
		}
	}

	return nil
}

// Keep returns the number of versions to keep, or its default.
func (c *ContentConfig) Keep() int {
	if c == nil || c.VersionsKeep <= 0 {
		return DefaultContentVersionsKeep
	}

	return c.VersionsKeep
}

// MaxSize returns the limit of the data of a version, or its default.
func (c *ContentConfig) MaxSize() int {
	if c == nil || c.VersionMaxSize <= 0 {
		return DefaultContentVersionMaxSize
	}

	return c.VersionMaxSize
}

// MaxAge returns the limit of the age in days, 0 for none.
func (c *ContentConfig) MaxAge() int {
	if c == nil {
		return 0
	}

	return c.VersionsMaxAge
}
