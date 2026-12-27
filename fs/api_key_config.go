package fs

const (
	defaultAPIKeyMaxLifetime = 365
	// A database cannot store any date. This limit is far away from the last one.
	maxAPIKeyMaxLifetime = 36500
)

// APIKeyConfig holds the configuration of the API keys for programs.
type APIKeyConfig struct {
	Disabled    bool `json:"disabled"`     // refuses all keys, default: false
	MaxLifetime int  `json:"max_lifetime"` // days until a new key expires at the latest, default: 365
}

// Clone creates a copy of APIKeyConfig.
func (kc *APIKeyConfig) Clone() *APIKeyConfig {
	if kc == nil {
		return nil
	}

	return &APIKeyConfig{Disabled: kc.Disabled, MaxLifetime: kc.MaxLifetime}
}

// IsDisabled reports whether API keys are turned off.
func (kc *APIKeyConfig) IsDisabled() bool {
	return kc != nil && kc.Disabled
}

// GetMaxLifetime returns the maximum lifetime of a key in days with the default value.
func (kc *APIKeyConfig) GetMaxLifetime() int {
	if kc == nil || kc.MaxLifetime <= 0 {
		return defaultAPIKeyMaxLifetime
	}

	return min(kc.MaxLifetime, maxAPIKeyMaxLifetime)
}
