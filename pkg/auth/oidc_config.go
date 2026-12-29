package auth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
)

// ProviderTypeOIDC is the type of the providers in the config that use OpenID Connect.
// They have a name of their own, so that there can be more than one.
const ProviderTypeOIDC = "oidc"

// maxIssuer is the size of the column. MySQL refuses longer values.
const maxIssuer = 255

const discoveryPath = "/.well-known/openid-configuration"

var oidcNameRegexp = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// reservedNames are the paths below /auth and the providers with their own code.
var reservedNames = []string{
	"me", "methods", "logout", "token", "exchange", "cli", "provider",
	ProviderLocal, ProviderOTP, ProviderGoogle, ProviderGithub,
}

// OIDCConfig is the entry of an OpenID Connect provider in AuthConfig.Providers.
type OIDCConfig struct {
	Type         string     `json:"type"`
	Issuer       string     `json:"issuer"`
	ClientID     string     `json:"client_id"`
	ClientSecret string     `json:"client_secret"` // empty for a public client
	Label        string     `json:"label"`         // name on the login button, default: the one of the entry
	Scopes       oidcScopes `json:"scopes"`        // default: openid email profile

	// NativeClientIDs are the IDs of other clients, such as mobile apps, whose ID tokens
	// are accepted by VerifyIDToken.
	NativeClientIDs []string `json:"native_client_ids"`

	FirstNameClaim string `json:"first_name_claim"` // default: given_name
	LastNameClaim  string `json:"last_name_claim"`  // default: family_name
	UsernameClaim  string `json:"username_claim"`   // default: preferred_username
	PictureClaim   string `json:"picture_claim"`    // default: picture

	// AssumeEmailVerified uses an email if the provider does not tell whether it is
	// verified. It is only safe if people can not choose their email at the provider.
	AssumeEmailVerified bool `json:"assume_email_verified"`
	// PreviousIssuer is an earlier address of the same provider. Its accounts belong to
	// Issuer after the next login. It is only safe if the IDs of the users are the same.
	PreviousIssuer string `json:"previous_issuer"`
	// AllowHTTP permits a provider without TLS on another host than localhost.
	AllowHTTP bool `json:"allow_http"`
}

// oidcScopes is a list or, as in a request, a text with spaces.
type oidcScopes []string

func (s *oidcScopes) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		*s = strings.Fields(text)
		return nil
	}

	var list []string
	if err := json.Unmarshal(data, &list); err != nil {
		return errors.New("scopes must be a list of texts")
	}
	*s = list

	return nil
}

// IsOIDCConfig reports whether the entry of a provider is for OpenID Connect.
func IsOIDCConfig(config fs.Map) bool {
	return fs.MapValue(config, "type", "") == ProviderTypeOIDC
}

// ParseOIDCConfig checks the entry of a provider and sets the defaults.
func ParseOIDCConfig(name string, entry fs.Map) (*OIDCConfig, error) {
	config, err := parseOIDCConfig(name, entry)
	if err != nil {
		return nil, fmt.Errorf("auth provider %q: %w", name, err)
	}

	return config, nil
}

func parseOIDCConfig(name string, entry fs.Map) (*OIDCConfig, error) {
	if !oidcNameRegexp.MatchString(name) {
		return nil, errors.New("the name can only have lower case letters, digits and -, and at most 64 characters")
	}
	if slices.Contains(reservedNames, name) || slices.Contains(fs.AuthProviders(), name) {
		return nil, errors.New("the name belongs to another provider or route, use a different one")
	}
	// MySQL sees no difference between such names, so they would share their accounts.
	for _, other := range fs.AuthProviders() {
		if strings.EqualFold(other, name) {
			return nil, fmt.Errorf("the name differs from the provider %q only in upper and lower case, use a different one", other)
		}
	}

	data, err := json.Marshal(entry)
	if err != nil {
		return nil, err
	}
	config := &OIDCConfig{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	// A setting with a typing error must not be ignored.
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(config); err != nil {
		return nil, err
	}

	if config.ClientID == "" {
		return nil, errors.New("client_id is not set")
	}
	if slices.Contains(config.NativeClientIDs, "") {
		return nil, errors.New("native_client_ids has an empty value")
	}
	if err := config.checkIssuer(); err != nil {
		return nil, err
	}

	if len(config.Scopes) == 0 {
		config.Scopes = oidcScopes{"openid", "email", "profile"}
	}
	if !slices.Contains(config.Scopes, "openid") {
		return nil, errors.New("scopes must contain openid")
	}

	for value, fallback := range map[*string]string{
		&config.Label:          name,
		&config.FirstNameClaim: "given_name",
		&config.LastNameClaim:  "family_name",
		&config.UsernameClaim:  "preferred_username",
		&config.PictureClaim:   "picture",
	} {
		if *value = strings.TrimSpace(*value); *value == "" {
			*value = fallback
		}
	}

	return config, nil
}

func (config *OIDCConfig) checkIssuer() error {
	if config.Issuer == "" {
		return errors.New("issuer is not set")
	}
	if len(config.Issuer) > maxIssuer {
		return fmt.Errorf("issuer must not be longer than %d characters", maxIssuer)
	}
	if config.PreviousIssuer == config.Issuer {
		return errors.New("previous_issuer must be another one than issuer")
	}

	issuer, err := url.Parse(config.Issuer)
	if err != nil || issuer.Hostname() == "" || issuer.User != nil || issuer.RawQuery != "" || issuer.Fragment != "" {
		// The error of the parser has the value, which can contain a password.
		return errors.New("issuer must be a URL such as https://login.example.com, without a user, query or fragment")
	}
	if strings.HasSuffix(issuer.Path, discoveryPath) {
		return fmt.Errorf("issuer must not contain %s", discoveryPath)
	}

	return config.checkScheme(issuer)
}

// checkScheme refuses addresses without TLS. Who can change the answers of the provider
// can log in as everyone.
func (config *OIDCConfig) checkScheme(address *url.URL) error {
	switch {
	case address.Scheme == "https":
		return nil
	case address.Scheme != "http":
		return fmt.Errorf("the URL %s must use https", address.Redacted())
	case config.AllowHTTP || isLocalhost(address.Hostname()):
		return nil
	default:
		return fmt.Errorf("the URL %s must use https, unless allow_http is set", address.Redacted())
	}
}

func isLocalhost(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}
