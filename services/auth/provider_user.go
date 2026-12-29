package authservice

import (
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
)

// findProviderUser returns the account of a person at a provider, or nil. It is found by
// the ID at the provider only, never by the email.
func (as *AuthService) findProviderUser(c fs.Context, providerUser *fs.User) (*fs.User, error) {
	user, err := db.Builder[*fs.User](as.DB()).
		Where(db.And(
			db.EQ("provider", providerUser.Provider),
			db.EQ("provider_id", providerUser.ProviderID),
		)).
		Select("id", "username", "email", "provider", "provider_id", "provider_username", "active", "roles").
		First(c)
	if db.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	if otherPerson(as.oidcProvider(providerUser.Provider), user, providerUser) {
		c.Logger().Errorf(
			"auth provider %s: login refused: the provider or provider_id of the user %s only differs in upper and lower case or accents",
			providerUser.Provider, user.ID,
		)
		return nil, errors.Unauthorized(auth.MSG_ACCOUNT_OF_OTHER_PERSON)
	}

	return user, nil
}

// otherPerson reports whether the database has found the account of someone else. The
// columns of MySQL do not distinguish between "a" and "A", but the names and IDs of
// OpenID Connect do. Other providers can have IDs that people type.
func otherPerson(provider *auth.OIDCAuthProvider, user, providerUser *fs.User) bool {
	return provider != nil && (user.Provider != providerUser.Provider || user.ProviderID != providerUser.ProviderID)
}

// replaceReservedUsername gives people another name if nobody can have the one that they
// have at a provider with OpenID Connect. They can often not change it there.
func (as *AuthService) replaceReservedUsername(providerUser *fs.User) {
	config := as.AppConfig()
	if config == nil || config.AuthConfig == nil || as.oidcProvider(providerUser.Provider) == nil {
		return
	}

	if auth.IsReservedUsername(config.AuthConfig.Registration, strings.TrimSpace(providerUser.Username)) {
		providerUser.Username = auth.FallbackUsername(providerUser.Provider, providerUser.ProviderID)
	}
}

// setFreeUsername replaces a username that someone else has here.
func (as *AuthService) setFreeUsername(c fs.Context, providerUser *fs.User) error {
	if providerUser.Username == "" {
		return nil
	}

	fallback := auth.FallbackUsername(providerUser.Provider, providerUser.ProviderID)
	for _, username := range []string{providerUser.Username, fallback} {
		count, err := db.Builder[*fs.User](as.DB()).Where(db.EQ("username", username)).Count(c)
		if err != nil {
			return err
		}
		if count == 0 {
			providerUser.Username = username
			return nil
		}
	}

	// Anyone can register the fallback to keep a person out.
	providerUser.Username = auth.FallbackUsername(providerUser.Provider, providerUser.ProviderID+"_"+utils.RandomString(8))
	return nil
}
