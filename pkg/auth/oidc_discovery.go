package auth

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/errors"
	"golang.org/x/oauth2"
)

// oidcConnection is what the discovery told about a provider.
type oidcConnection struct {
	provider *oidc.Provider
	oauth    *oauth2.Config
	keys     *oidcKeys

	hasUserInfo bool
	// sendsIssuer tells that a callback without the issuer is not from this provider.
	sendsIssuer bool
}

type oidcMetadata struct {
	AuthURL      string   `json:"authorization_endpoint"`
	TokenURL     string   `json:"token_endpoint"`
	KeysURL      string   `json:"jwks_uri"`
	UserInfoURL  string   `json:"userinfo_endpoint"`
	TokenAuth    []string `json:"token_endpoint_auth_methods_supported"`
	IssuerInCode bool     `json:"authorization_response_iss_parameter_supported"`
}

// connect returns the connection and creates it at the first login, so that the app
// starts without the provider. Requests wait for each other, and share a failure for a
// while, so that many logins do not become many requests.
func (op *OIDCAuthProvider) connect(log logger.Logger) (*oidcConnection, error) {
	op.mu.Lock()
	defer op.mu.Unlock()
	if op.connection != nil {
		return op.connection, nil
	}

	unavailable := errors.ServiceUnavailable("Login with %s is not possible at the moment. Please try again later", op.Label())
	if time.Since(op.failedAt) < op.limits.retry {
		return nil, unavailable
	}

	connection, err := op.discover()
	if err != nil {
		op.failedAt = time.Now()
		log.Errorf("auth provider %s: the discovery at %s failed: %s", op.name, op.config.Issuer, op.logText(err))
		return nil, unavailable
	}
	op.connection = connection

	return connection, nil
}

func (op *OIDCAuthProvider) discover() (*oidcConnection, error) {
	// The request of the first user must not decide how long it can take.
	ctx, cancel := op.context()
	defer cancel()
	provider, err := oidc.NewProvider(ctx, op.config.Issuer)
	if err != nil {
		return nil, err
	}

	metadata := oidcMetadata{}
	if err := provider.Claims(&metadata); err != nil {
		return nil, err
	}
	for name, value := range map[string]string{
		"authorization_endpoint": metadata.AuthURL,
		"token_endpoint":         metadata.TokenURL,
		"jwks_uri":               metadata.KeysURL,
	} {
		if err := op.checkEndpoint(name, value); err != nil {
			return nil, err
		}
	}
	if metadata.UserInfoURL != "" {
		if err := op.checkEndpoint("userinfo_endpoint", metadata.UserInfoURL); err != nil {
			return nil, err
		}
	}

	endpoint := provider.Endpoint()
	endpoint.AuthStyle = op.authStyle(metadata.TokenAuth)

	return &oidcConnection{
		provider: provider,
		oauth: &oauth2.Config{
			ClientID:     op.config.ClientID,
			ClientSecret: op.config.ClientSecret,
			RedirectURL:  op.redirectURL,
			Endpoint:     endpoint,
			Scopes:       op.config.Scopes,
		},
		keys:        newOIDCKeys(metadata.KeysURL, op.limits),
		hasUserInfo: metadata.UserInfoURL != "",
		sendsIssuer: metadata.IssuerInCode,
	}, nil
}

func (op *OIDCAuthProvider) checkEndpoint(name, value string) error {
	endpoint, err := url.Parse(value)
	if err != nil || endpoint.Host == "" {
		return fmt.Errorf("%s is not a URL", name)
	}
	if err := op.config.checkScheme(endpoint); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}

	return nil
}

// authStyle returns how the client secret is sent. If the provider supports both ways,
// the client may still be registered for one of them, so the library tries them.
func (op *OIDCAuthProvider) authStyle(methods []string) oauth2.AuthStyle {
	basic := len(methods) == 0 || slices.Contains(methods, "client_secret_basic")
	post := slices.Contains(methods, "client_secret_post")
	switch {
	case op.config.ClientSecret == "" || post && !basic:
		return oauth2.AuthStyleInParams
	case basic && !post:
		return oauth2.AuthStyleInHeader
	default:
		return oauth2.AuthStyleAutoDetect
	}
}

// context is for requests to the provider. They do not end with the request of a user,
// because others can wait for the same answer.
func (op *OIDCAuthProvider) context() (context.Context, context.CancelFunc) {
	ctx := oidc.ClientContext(context.Background(), op.client)
	return context.WithTimeout(ctx, 2*op.limits.request)
}
