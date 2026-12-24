package authservice

import (
	"context"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/fastschema/fastschema/pkg/errors"
)

// fireOnPreUserRegister runs the PreUserRegister hook chain (built-in policy +
// custom hooks). Shared with the local path (wired via LocalProvider.Init).
func (as *AuthService) fireOnPreUserRegister(ctx context.Context, in *fs.RegistrationInput) error {
	cfg := as.AppConfig()
	if cfg == nil || cfg.Hooks == nil {
		return nil
	}
	return fs.RunPreUserRegisterHooks(ctx, cfg.Hooks.PreUserRegister, in)
}

func (as *AuthService) Me(c fs.Context, _ any) (*fs.User, error) {
	if c.User() == nil {
		return nil, errors.Unauthorized()
	}

	// All fields of the user are returned if only relations are selected.
	user, err := db.Builder[*fs.User](as.DB()).Where(db.EQ("id", c.User().ID)).Select("roles").Only(c)
	if err != nil {
		if db.IsNotFound(err) {
			return nil, errors.Unauthorized()
		}
		return nil, err
	}

	return user, nil
}

func (as *AuthService) Login(c fs.Context, _ any) (_ any, err error) {
	provider := as.GetAuthProvider(c.Arg("provider"))
	if provider == nil {
		return nil, errors.NotFound("invalid auth provider")
	}

	// The carrier is relayed as the OAuth `state`; for browser-bound modes its
	// nonce is also stored in a cookie that the callback matches.
	carrier, parsed, err := as.buildLoginCarrier(c)
	if err != nil {
		return nil, err
	}
	injectAuthState(c, carrier)
	as.bindStateCookie(c, parsed)

	return provider.Login(c)
}

func (as *AuthService) Callback(c fs.Context, _ any) (u *fs.JWTTokens, err error) {
	provider := as.GetAuthProvider(c.Arg("provider"))
	if provider == nil {
		return nil, errors.NotFound("invalid auth provider")
	}

	// Verify `state` before trusting the provider exchange; for browser-bound
	// modes also require the binding cookie set at login to match.
	carrier, err := as.readVerifiedCarrier(c)
	if err != nil {
		return nil, err
	}
	if err := verifyStateBinding(c, carrier); err != nil {
		return nil, err
	}

	user, err := provider.Callback(c)
	if err != nil {
		return nil, err
	}

	if user == nil {
		return nil, errors.Unauthorized("invalid user")
	}

	tokens, err := as.createLoginResponse(c, user)
	if err != nil {
		return nil, err
	}

	return as.deliverSocialLogin(c, carrier, tokens)
}

func (as *AuthService) VerifyIDToken(c fs.Context, payload fs.IDToken) (u *fs.JWTTokens, err error) {
	provider := as.GetAuthProvider(c.Arg("provider"))
	if provider == nil {
		return nil, errors.NotFound("invalid auth provider")
	}

	user, err := provider.VerifyIDToken(c, payload)
	if err != nil {
		return nil, err
	}

	if user == nil {
		return nil, errors.Unauthorized("invalid user")
	}

	return as.createLoginResponse(c, user)
}

func (as *AuthService) createLoginResponse(c fs.Context, providerUser *fs.User) (*fs.JWTTokens, error) {
	// All users without an ID would share one account.
	if providerUser.ProviderID == "" {
		return nil, errors.Unauthorized("invalid user")
	}

	loginUser, err := db.Builder[*fs.User](as.DB()).
		Where(db.And(
			db.EQ("provider", providerUser.Provider),
			db.EQ("provider_id", providerUser.ProviderID),
		)).
		Select("id", "username", "email", "provider", "provider_id", "provider_username", "active", "roles").
		First(c)
	if err != nil && !db.IsNotFound(err) {
		return nil, err
	}

	if loginUser == nil {
		if loginUser, err = as.createUser(c, providerUser); err != nil {
			return nil, err
		}
	} else if !loginUser.Active {
		return nil, errors.Unauthorized(auth.MSG_USER_IS_INACTIVE)
	}

	return as.GenerateJWTTokens(c, loginUser)
}

func (as *AuthService) createUser(c fs.Context, providerUser *fs.User) (*fs.User, error) {
	// Run the registration hook chain (built-in policy + custom hooks) before any
	// DB work so social login cannot bypass signup restrictions. Hooks may
	// normalize email/username; apply the result before lookups and persist.
	in := &fs.RegistrationInput{
		Email:      strings.TrimSpace(providerUser.Email),
		Username:   strings.TrimSpace(providerUser.Username),
		Provider:   providerUser.Provider,
		ProviderID: providerUser.ProviderID,
		IsOAuth:    true,
	}
	if err := as.fireOnPreUserRegister(c, in); err != nil {
		return nil, err
	}
	providerUser.Email = strings.TrimSpace(in.Email)
	providerUser.Username = strings.TrimSpace(in.Username)

	// An account is never linked by its email, whatever the provider says about it.
	if providerUser.Email != "" {
		count, err := db.Builder[*fs.User](as.DB()).
			Where(db.In("email", []any{providerUser.Email, strings.ToLower(providerUser.Email)})).
			Count(c)
		if err != nil {
			return nil, err
		}
		if count > 0 {
			return nil, errors.Unauthorized(auth.MSG_EXISTING_USER_WITH_EMAIL)
		}
	}

	// Someone else can have the same username here.
	if providerUser.Username != "" {
		count, err := db.Builder[*fs.User](as.DB()).Where(db.EQ("username", providerUser.Username)).Count(c)
		if err != nil {
			return nil, err
		}
		if count > 0 {
			providerUser.Username = providerUser.Provider + "_" + providerUser.ProviderID
		}
	}

	// Resolve the role by name from cache; role name is the stable identifier across deployments.
	// Fail closed: refuse to create an orphan user if the role is missing from cache.
	role := as.RoleByName(fs.RoleUser.Name)
	if role == nil {
		c.Logger().Errorf("role '%s' not found in cache; cannot create new social user", fs.RoleUser.Name)
		return nil, errors.InternalServerError("user role not available")
	}

	// Bootstrap: a configured admin email is granted the admin role on its first
	// federated login. Trusts the provider-supplied email; only enable this for
	// providers that return verified emails.
	if as.isAdminEmail(providerUser.Email) {
		if adminRole := as.RoleByName(fs.RoleAdmin.Name); adminRole != nil {
			role = adminRole
		} else {
			c.Logger().Errorf("role '%s' not found in cache; admin email falls back to user role", fs.RoleAdmin.Name)
		}
	}

	userEntity := fs.Map{
		"provider":          providerUser.Provider,
		"provider_id":       providerUser.ProviderID,
		"provider_username": providerUser.ProviderUsername,
		"active":            true,
		"roles":             []*entity.Entity{entity.New(role.ID)},
	}

	// The columns are unique, so only one user could have an empty value.
	if providerUser.Username != "" {
		userEntity["username"] = providerUser.Username
	}

	if providerUser.Email != "" {
		userEntity["email"] = providerUser.Email
	}

	if providerUser.FirstName != "" {
		userEntity["first_name"] = providerUser.FirstName
	}

	if providerUser.LastName != "" {
		userEntity["last_name"] = providerUser.LastName
	}

	if providerUser.ProviderProfileImage != "" {
		userEntity["provider_profile_image"] = providerUser.ProviderProfileImage
	}

	newUser, err := db.Create[*fs.User](c, as.DB(), userEntity)
	if err != nil {
		return nil, err
	}

	// Carry the resolved role object so GenerateJWTTokens encodes the real role ID in the token.
	newUser.Roles = []*fs.Role{role}

	return newUser, nil
}
