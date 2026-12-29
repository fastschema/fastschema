package fs

// MCPConfig controls the server for the Model Context Protocol, which lets AI clients use
// the content with the permissions of an API key. It is off by default.
type MCPConfig struct {
	Enabled bool `json:"enabled"`
}

// IsEnabled returns whether the server is turned on.
func (c *MCPConfig) IsEnabled() bool {
	return c != nil && c.Enabled
}

// Clone returns a copy of the config.
func (c *MCPConfig) Clone() *MCPConfig {
	if c == nil {
		return nil
	}

	clone := *c
	return &clone
}
