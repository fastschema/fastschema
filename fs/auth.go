package fs

import (
	"fmt"
	"maps"
	"sort"
	"sync"
)

type IDToken struct {
	IDToken   string `json:"id_token"`
	Code      string `json:"code,omitempty"`
	FirstName string `json:"first_name,omitempty"`
	LastName  string `json:"last_name,omitempty"`
}

type AuthProviderMaker func(Map, string) (AuthProvider, error)
type AuthProvider interface {
	Name() string
	Login(Context) (any, error)
	Callback(Context) (*User, error)
	VerifyIDToken(Context, IDToken) (*User, error)
}

// LabeledAuthProvider is an auth provider with a name for its login button.
type LabeledAuthProvider interface {
	AuthProvider
	Label() string
}

var (
	authProviderMakersMu sync.RWMutex
	authProviderMakers   = make(map[string]AuthProviderMaker)
)

// RegisterAuthProviderMaker makes an auth provider factory available by the provided name.
// If RegisterAuthProviderMaker is called twice with the same name or if auth provider factory is nil, it panics.
func RegisterAuthProviderMaker(name string, fn AuthProviderMaker) {
	authProviderMakersMu.Lock()
	defer authProviderMakersMu.Unlock()
	if fn == nil {
		panic("auth: Register auth provider is nil")
	}
	if _, dup := authProviderMakers[name]; dup {
		panic("auth: Register called twice for auth provider " + name)
	}
	authProviderMakers[name] = fn
}

// CreateAuthProvider creates an auth provider by the provided name.
func CreateAuthProvider(name string, config Map, redirectURL string) (AuthProvider, error) {
	authProviderMakersMu.RLock()
	defer authProviderMakersMu.RUnlock()
	fn, ok := authProviderMakers[name]
	if !ok {
		return nil, fmt.Errorf("auth: unknown auth provider %q", name)
	}
	return fn(config, redirectURL)
}

// AuthProviders returns a sorted list of the names of the registered auth providers.
func AuthProviders() []string {
	authProviderMakersMu.RLock()
	defer authProviderMakersMu.RUnlock()
	list := make([]string, 0, len(authProviderMakers))
	for name := range authProviderMakers {
		list = append(list, name)
	}
	sort.Strings(list)
	return list
}

// OTPConfig holds configuration for OTP-based passwordless authentication
type OTPConfig struct {
	Enabled     bool `json:"enabled"`      // default: false
	Length      int  `json:"length"`       // default: 6
	Expiration  int  `json:"expiration"`   // default: 300 = 5 minutes
	MaxAttempts int  `json:"max_attempts"` // default: 3
}

// Clone creates a deep copy of OTPConfig
func (oc *OTPConfig) Clone() *OTPConfig {
	if oc == nil {
		return nil
	}
	return &OTPConfig{
		Enabled:     oc.Enabled,
		Length:      oc.Length,
		Expiration:  oc.Expiration,
		MaxAttempts: oc.MaxAttempts,
	}
}

// GetLength returns the OTP length with default value
func (oc *OTPConfig) GetLength() int {
	if oc == nil || oc.Length <= 0 {
		return 6
	}
	return oc.Length
}

// GetExpiration returns the OTP expiration in seconds with default value
func (oc *OTPConfig) GetExpiration() int {
	if oc == nil || oc.Expiration <= 0 {
		return 300 // 5 minutes
	}
	return oc.Expiration
}

// GetMaxAttempts returns the maximum attempts with default value
func (oc *OTPConfig) GetMaxAttempts() int {
	if oc == nil || oc.MaxAttempts <= 0 {
		return 3
	}
	return oc.MaxAttempts
}

// RegistrationPolicy is the opt-in built-in validation applied to self-service
// signup (local + OAuth). All fields are optional; a nil policy (or all-zero
// fields) blocks nothing. It runs as the first PreUserRegister hook so custom
// hooks (e.g. disposable-email or free-webmail checks, invite gating) chain
// after it. Anything beyond these basics is meant to be done via a custom
// OnPreUserRegister hook.
type RegistrationPolicy struct {
	AllowedEmailDomains []string `json:"allowed_email_domains"` // non-empty = allowlist (only these domains)
	BlockedEmailDomains []string `json:"blocked_email_domains"` // explicit deny list
	ReservedUsernames   []string `json:"reserved_usernames"`    // admin, root, system, ...
	NormalizeEmail      bool     `json:"normalize_email"`       // lowercase domain + IDN punycode
}

// CLILoginConfig holds the opt-in configuration for CLI / native-app login
// (RFC 8252 loopback flow). Disabled by default; AllowedRedirectHosts is the
// allowlist of non-loopback https hosts permitted as the loopback target
// (loopback addresses are always allowed regardless of this list).
type CLILoginConfig struct {
	Enabled              bool     `json:"enabled"`                // default: false (feature gated off)
	AllowedRedirectHosts []string `json:"allowed_redirect_hosts"` // non-loopback https hosts, exact match
}

// Clone creates a deep copy of CLILoginConfig.
func (cc *CLILoginConfig) Clone() *CLILoginConfig {
	if cc == nil {
		return nil
	}
	return &CLILoginConfig{
		Enabled:              cc.Enabled,
		AllowedRedirectHosts: append([]string{}, cc.AllowedRedirectHosts...),
	}
}

type AuthConfig struct {
	EnabledProviders     []string            `json:"enabled_providers"`
	Providers            map[string]Map      `json:"providers"`
	AccessTokenLifetime  int                 `json:"access_token_lifetime"`  // default: 15 minutes if refresh token is enabled, 7 days if refresh token is disabled
	RefreshTokenLifetime int                 `json:"refresh_token_lifetime"` // default: 604800 = 7 days)
	EnableRefreshToken   bool                `json:"enable_refresh_token"`   // default: false
	TokenCheckCache      int                 `json:"token_check_cache"`      // seconds that a check of an access token against the database is reused, default: 30, negative: check on every request
	OTP                  *OTPConfig          `json:"otp"`                    // OTP configuration
	RateLimit            *RateLimitConfig    `json:"rate_limit"`             // limits for login, recovery and OTP attempts, on by default
	Registration         *RegistrationPolicy `json:"registration"`           // opt-in signup policy
	CLILogin             *CLILoginConfig     `json:"cli_login"`              // opt-in CLI / native-app login
	APIKey               *APIKeyConfig       `json:"api_key"`                // API keys for programs, on by default

	// DisableLocalLogin turns off password-based (and passwordless OTP) login so
	// only federated providers remain. Password and OTP are single- or
	// email-channel factors; delegating to an identity provider lets the
	// organization enforce MFA at the provider. The local provider stays
	// registered (email-change, admin password reset), only the login/OTP and
	// self-service signup surfaces are gated off.
	DisableLocalLogin bool `json:"disable_local_login"` // default: false

	// AdminEmails are granted the admin role on their first federated login. This
	// bootstraps the root account when local login is disabled (no password root
	// can sign in). Only trust providers that return verified emails.
	AdminEmails []string `json:"admin_emails"`
}

func (ac *AuthConfig) Clone() *AuthConfig {
	if ac == nil {
		return nil
	}

	clone := &AuthConfig{
		EnabledProviders:     make([]string, len(ac.EnabledProviders)),
		Providers:            make(map[string]Map),
		AccessTokenLifetime:  ac.AccessTokenLifetime,
		RefreshTokenLifetime: ac.RefreshTokenLifetime,
		EnableRefreshToken:   ac.EnableRefreshToken,
		TokenCheckCache:      ac.TokenCheckCache,
		OTP:                  ac.OTP.Clone(),
		RateLimit:            ac.RateLimit.Clone(),
		Registration:         ac.Registration.Clone(),
		CLILogin:             ac.CLILogin.Clone(),
		APIKey:               ac.APIKey.Clone(),
		DisableLocalLogin:    ac.DisableLocalLogin,
	}

	if ac.AdminEmails != nil {
		clone.AdminEmails = append([]string{}, ac.AdminEmails...)
	}

	copy(clone.EnabledProviders, ac.EnabledProviders)

	maps.Copy(clone.Providers, ac.Providers)

	return clone
}

// Clone creates a deep copy of RegistrationPolicy.
func (rp *RegistrationPolicy) Clone() *RegistrationPolicy {
	if rp == nil {
		return nil
	}
	return &RegistrationPolicy{
		AllowedEmailDomains: append([]string{}, rp.AllowedEmailDomains...),
		BlockedEmailDomains: append([]string{}, rp.BlockedEmailDomains...),
		ReservedUsernames:   append([]string{}, rp.ReservedUsernames...),
		NormalizeEmail:      rp.NormalizeEmail,
	}
}
