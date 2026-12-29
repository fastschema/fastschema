package authservice

import (
	"slices"
	"strings"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/expr"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/google/uuid"
)

// providerArgs describes the parameter with the providers of this app. Other apps in the
// same process can have different ones.
func providerArgs(providers map[string]fs.AuthProvider) fs.Args {
	names := []string{}
	for name := range providers {
		if name != auth.ProviderLocal && name != auth.ProviderOTP {
			names = append(names, name)
		}
	}
	slices.Sort(names)

	return fs.Args{
		"provider": fs.Arg{
			Required:    true,
			Type:        fs.TypeString,
			Description: "The auth provider name. Available providers: " + strings.Join(names, ", "),
			Example:     "google",
		},
	}
}

type AppLike interface {
	DB() db.Client
	Key() string
	Config() *fs.Config
	GetAuthProvider(string) fs.AuthProvider
	Roles() []*fs.Role
	JwtCustomClaimsFunc() fs.JwtCustomClaimsFunc
	Mailer(names ...string) fs.Mailer
}

type AuthService struct {
	DB                  func() db.Client
	AppKey              func() string
	AppConfig           func() *fs.Config
	GetAuthProvider     func(string) fs.AuthProvider
	Roles               func() []*fs.Role
	JwtCustomClaimsFunc func() fs.JwtCustomClaimsFunc
	Mailer              func(names ...string) fs.Mailer

	// otcStore backs the CLI / native-app login one-time codes. It is a
	// per-service singleton (the service is constructed once per app), so the
	// store is shared across requests without leaking between them.
	otcStore *otcStore

	tokenChecks *tokenChecks

	apiKeys    *apiKeyStore
	apiKeyUses *apiKeyUses
	apiKeyLog  *logLimit
	authGroups []string // the IDs of the resources with the routes of CreateResource
}

func New(app AppLike) *AuthService {
	as := &AuthService{
		DB:                  app.DB,
		AppKey:              app.Key,
		AppConfig:           app.Config,
		GetAuthProvider:     app.GetAuthProvider,
		Roles:               app.Roles,
		JwtCustomClaimsFunc: app.JwtCustomClaimsFunc,
		Mailer:              app.Mailer,
		otcStore:            newOTCStore(),
		tokenChecks:         &tokenChecks{},
		apiKeyLog:           &logLimit{},
		authGroups:          []string{"api.auth"},
	}
	as.apiKeys = &apiKeyStore{load: as.loadAPIKeys}
	as.apiKeyUses = &apiKeyUses{save: as.saveAPIKeyUse}

	return as
}

// GetAccessTokenExpiration returns the access token expiration duration
func (as *AuthService) GetAccessTokenExpiration() time.Duration {
	config := as.AppConfig()
	if config != nil && config.AuthConfig != nil && config.AuthConfig.AccessTokenLifetime > 0 {
		return time.Duration(config.AuthConfig.AccessTokenLifetime) * time.Second
	}
	// Default to 7 days if refresh token is disabled
	// When refresh token is enabled, use 15 minutes
	if as.IsRefreshTokenEnabled() {
		return 15 * time.Minute
	}
	return 7 * 24 * time.Hour
}

// GetRefreshTokenExpiration returns the refresh token expiration duration
func (as *AuthService) GetRefreshTokenExpiration() time.Duration {
	config := as.AppConfig()
	if config != nil && config.AuthConfig != nil && config.AuthConfig.RefreshTokenLifetime > 0 {
		return time.Duration(config.AuthConfig.RefreshTokenLifetime) * time.Second
	}
	return 7 * 24 * time.Hour // Default 7 days
}

// IsRefreshTokenEnabled returns whether refresh token feature is enabled
func (as *AuthService) IsRefreshTokenEnabled() bool {
	config := as.AppConfig()
	if config != nil && config.AuthConfig != nil {
		return config.AuthConfig.EnableRefreshToken
	}
	return false
}

func (as *AuthService) CreateResource(api *fs.Resource, authProviders map[string]fs.AuthProvider) {
	localAuthProvider := as.
		GetAuthProvider(auth.ProviderLocal).(*auth.LocalProvider)

	authGroup := api.Group("auth").
		Add(fs.Get("me", as.Me, &fs.Meta{Public: true})).
		Add(fs.Get("methods", as.AuthMethods, &fs.Meta{Public: true})).
		Add(fs.Post("logout", as.logoutRequest, &fs.Meta{
			Public:     true,
			Signatures: fs.Signatures{&RefreshTokenRequest{}, true},
		})).
		Add(fs.Post("token/refresh", as.RefreshToken, &fs.Meta{Public: true})).
		// Redeems a one-time code minted by the web social callback or the cli
		// flow; ungated since codes only exist once minted (gate is at mint time).
		Add(fs.Post("exchange", as.Exchange, &fs.Meta{Public: true}))

	as.authGroups = append(as.authGroups, authGroup.ID())

	localGroup := authGroup.Group(auth.ProviderLocal)
	localGroup.Add(
		// login stays registered but the wrapper returns 403 when local login is
		// disabled, mirroring the always-registered/handler-gated cli routes.
		fs.Post("login", as.LocalLoginWrapper(localAuthProvider), &fs.Meta{Public: true}),
		// email/change requires an authenticated caller; the handler enforces
		// c.User() != nil (Public avoids needing a per-user permission entry). Kept
		// available in every mode so existing accounts can still manage their email.
		fs.Post("email/change", localAuthProvider.ChangeEmail, &fs.Meta{Public: true}),
		fs.Post("email/confirm", localAuthProvider.ConfirmEmailChange, &fs.Meta{Public: true}),
	)

	// Self-service password signup/recovery only applies when password login is
	// on; drop these routes entirely in federated-only mode.
	if !as.IsLocalLoginDisabled() {
		localGroup.Add(
			fs.Post("register", localAuthProvider.Register, &fs.Meta{Public: true}),
			fs.Post("activate", localAuthProvider.Activate, &fs.Meta{Public: true}),
			fs.Post("activate/send", localAuthProvider.SendActivationLink, &fs.Meta{Public: true}),
			fs.Post("recover", localAuthProvider.Recover, &fs.Meta{Public: true}),
			fs.Post("recover/check", localAuthProvider.RecoverCheck, &fs.Meta{Public: true}),
			fs.Post("recover/reset", localAuthProvider.ResetPassword, &fs.Meta{Public: true}),
			// Like email/change, the handler requires a signed-in user.
			fs.Post("password/change", localAuthProvider.ChangePassword, &fs.Meta{Public: true}),
		)
	}

	// OTP passwordless login endpoints. Gated off alongside local login: an
	// email code is a single factor and does not satisfy federated-only sign-in.
	if otpProvider, ok := as.GetAuthProvider(auth.ProviderOTP).(*auth.OTPProvider); ok &&
		otpProvider.IsEnabled() && !as.IsLocalLoginDisabled() {
		authGroup.Group("otp").
			Add(
				fs.Post("request", as.OTPRequestWrapper(otpProvider), &fs.Meta{Public: true}),
				fs.Post("verify", as.OTPVerifyWrapper(otpProvider), &fs.Meta{Public: true}),
			)
	}

	// Always registered; each handler returns 403 when the feature is disabled,
	// keeping route registration static regardless of config.
	cliGroup := authGroup.Group("cli")
	cliGroup.Add(fs.Post("initiate", as.CLIInitiate, &fs.Meta{Public: true}))
	cliGroup.Group("login").Add(
		fs.Post("local", as.CLILocalLogin, &fs.Meta{Public: true}),
		fs.Post("otp", as.CLIOTPLogin, &fs.Meta{Public: true}),
	)

	if len(authProviders) > 1 {
		authGroup.Group("provider", &fs.Meta{
			Prefix: "/:provider",
			Args:   providerArgs(authProviders),
		}).Add(
			fs.NewResource("login", as.Login, &fs.Meta{
				Public: true,
				Get:    "/login",
			}),
			fs.NewResource("callback", as.Callback, &fs.Meta{
				Public: true,
				Get:    "/callback",
				Post:   "/callback",
			}),
			fs.NewResource("verify_idtoken", as.VerifyIDToken, &fs.Meta{
				Public: true,
				Post:   "/verify_idtoken",
			}),
		)
	}
}

func (as *AuthService) AuthUserCan(c fs.Context, user *fs.User, resourceID string) bool {
	exprConfig := expr.Config{
		DB: func() expr.DBLike {
			return as.DB()
		},
	}

	// Check for all user roles for this action.
	// If any role has permission value allow, then allow.
	for _, role := range user.Roles {
		// The permission comes first, because a rule of a role can use the database.
		permission := as.GetPermission(role.ID, resourceID)
		if permission == nil || permission.IsDenied() {
			continue
		}

		if err := role.Check(c, exprConfig); err != nil {
			c.Logger().Error(err)
			continue
		}

		if err := permission.Check(c, exprConfig); err == nil {
			return true
		} else {
			c.Logger().Error(err)
		}
	}

	return false
}

// RoleByName returns the first role matching the given name from the in-memory cache.
// Role name is the stable identifier; IDs are random per-deployment.
// Returns nil if not found.
func (as *AuthService) RoleByName(name string) *fs.Role {
	for _, r := range as.Roles() {
		if r.Name == name {
			return r
		}
	}
	return nil
}

// RolesByName returns all roles matching the given names from the in-memory cache.
// Role name is the stable identifier; IDs are random per-deployment.
func (as *AuthService) RolesByName(names ...string) []*fs.Role {
	result := []*fs.Role{}
	for _, r := range as.Roles() {
		for _, name := range names {
			if r.Name == name {
				result = append(result, r)
			}
		}
	}
	return result
}

func (as *AuthService) GetRolesFromIDs(ids []uuid.UUID) []*fs.Role {
	result := []*fs.Role{}
	roles := as.Roles()

	for _, role := range roles {
		for _, id := range ids {
			if role.ID == id {
				result = append(result, role)
			}
		}
	}

	return result
}

// matchResource reports whether a permission pattern covers a resource.
// "a.b.*" covers "a.b" and everything below it, but not its sibling "a.b_c".
func matchResource(pattern, resource string) bool {
	if pattern == resource {
		return true
	}

	parent, isWildcard := strings.CutSuffix(pattern, ".*")

	return isWildcard && (parent == "" || resource == parent || strings.HasPrefix(resource, parent+"."))
}

// GetPermission returns the permission of a role for a resource, or nil. If more
// than one matches, the most specific one counts: "a.b.c", then "a.b.*", then "a.*".
func (as *AuthService) GetPermission(roleID uuid.UUID, resource string) *fs.Permission {
	var matched *fs.Permission
	for _, role := range as.Roles() {
		if role.ID != roleID {
			continue
		}

		for _, permission := range role.Permissions {
			if permission.Resource == resource {
				return permission
			}

			if (matched == nil || len(permission.Resource) > len(matched.Resource)) &&
				matchResource(permission.Resource, resource) {
				matched = permission
			}
		}
	}

	return matched
}
