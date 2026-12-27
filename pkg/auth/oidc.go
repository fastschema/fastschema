package auth

import (
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"golang.org/x/oauth2"
)

// OIDCAuthProvider signs in the users of an OpenID Connect provider.
type OIDCAuthProvider struct {
	name        string
	config      *OIDCConfig
	redirectURL string
	key         func() string
	limits      oidcLimits
	client      *http.Client
	finished    finishedLogins

	mu         sync.Mutex
	connection *oidcConnection
	failedAt   time.Time
}

// NewOIDCAuthProvider creates the provider with the name from its entry in the config. It
// makes no requests. The key encrypts the cookies of running logins.
func NewOIDCAuthProvider(name string, entry fs.Map, redirectURL string, key func() string) (*OIDCAuthProvider, error) {
	config, err := ParseOIDCConfig(name, entry)
	if err != nil {
		return nil, err
	}

	return &OIDCAuthProvider{
		name:        name,
		config:      config,
		redirectURL: redirectURL,
		key:         key,
		limits:      defaultOIDCLimits,
		client:      newOIDCClient(defaultOIDCLimits),
	}, nil
}

func (op *OIDCAuthProvider) Name() string {
	return op.name
}

// Label returns the name for the login button, such as the one of a company.
func (op *OIDCAuthProvider) Label() string {
	return op.config.Label
}

// Issuer returns the issuer that the IDs of the users belong to.
func (op *OIDCAuthProvider) Issuer() string {
	return op.config.Issuer
}

// PreviousIssuer returns the issuer that this one may replace, or an empty text.
func (op *OIDCAuthProvider) PreviousIssuer() string {
	return op.config.PreviousIssuer
}

func (op *OIDCAuthProvider) Login(c fs.Context) (any, error) {
	connection, err := op.connect(c.Logger())
	if err != nil {
		return nil, err
	}

	state := c.Arg("auth_state")
	if state == "" {
		state = utils.RandomString(16)
	}
	login, err := op.startLogin(c, state)
	if err != nil {
		return nil, err
	}

	return nil, c.Redirect(connection.oauth.AuthCodeURL(
		state,
		oidc.Nonce(login.Nonce),
		oauth2.S256ChallengeOption(login.Verifier),
	))
}

func (op *OIDCAuthProvider) Callback(c fs.Context) (*fs.User, error) {
	login, err := op.finishLogin(c)
	if err != nil {
		return nil, err
	}
	connection, err := op.connect(c.Logger())
	if err != nil {
		return nil, err
	}
	if err := op.checkCallback(c, connection); err != nil {
		return nil, op.refuse(c, err)
	}

	ctx, cancel := op.context()
	defer cancel()
	token, err := connection.oauth.Exchange(ctx, c.Arg("code"), oauth2.VerifierOption(login.Verifier))
	if err != nil {
		return nil, op.refuse(c, err)
	}
	claims, err := op.verifyLogin(ctx, connection, token, login.Nonce)
	if err != nil {
		return nil, op.refuse(c, err)
	}
	if err := op.addUserInfo(ctx, connection, token, claims); err != nil {
		return nil, op.refuse(c, err)
	}

	return op.user(claims), nil
}

// checkCallback checks the parameters with which the provider sent the browser back.
func (op *OIDCAuthProvider) checkCallback(c fs.Context, connection *oidcConnection) error {
	// Another provider could have sent a code of its own.
	issuer := c.Arg("iss")
	if issuer != op.config.Issuer && (issuer != "" || connection.sendsIssuer) {
		return fmt.Errorf("the callback is from the issuer %q", issuer)
	}
	if message := c.Arg("error"); message != "" {
		return fmt.Errorf("the provider answered %s: %s", message, c.Arg("error_description"))
	}
	if c.Arg("code") == "" {
		return errors.New("the callback has no code")
	}

	return nil
}

// refuse logs why a login failed. The answer does not tell it, because the reason can
// help an attacker and people can not do anything about it.
func (op *OIDCAuthProvider) refuse(c fs.Context, reason error) error {
	c.Logger().Errorf("auth provider %s: login refused: %s", op.name, op.logText(reason))
	return errors.Unauthorized("Login with %s failed. Please try again", op.Label())
}

// VerifyIDToken signs in the user of an app that got the ID token from the provider.
func (op *OIDCAuthProvider) VerifyIDToken(c fs.Context, t fs.IDToken) (*fs.User, error) {
	if t.IDToken == "" {
		return nil, errors.BadRequest("id token is required")
	}
	connection, err := op.connect(c.Logger())
	if err != nil {
		return nil, err
	}

	ctx, cancel := op.context()
	defer cancel()
	clientIDs := append([]string{op.config.ClientID}, op.config.NativeClientIDs...)
	_, claims, err := op.verifyToken(ctx, connection, t.IDToken, clientIDs)
	if err != nil {
		return nil, op.refuse(c, err)
	}

	return op.user(claims), nil
}
