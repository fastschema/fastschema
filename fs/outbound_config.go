package fs

import "slices"

// OutboundConfig limits the requests to addresses that are not trusted, such as those
// of plugins.
type OutboundConfig struct {
	// AllowedNetworks are IP addresses or CIDR ranges that these requests can reach
	// although they are not public. The default is empty.
	AllowedNetworks []string `json:"allowed_networks"`
}

// Clone returns a deep copy of the outbound config.
func (c *OutboundConfig) Clone() *OutboundConfig {
	if c == nil {
		return nil
	}

	return &OutboundConfig{AllowedNetworks: slices.Clone(c.AllowedNetworks)}
}
