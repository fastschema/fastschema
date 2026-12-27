package authservice

import (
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
		// This returns all fields. A database whose migration was not applied has no
		// provider_issuer, and the other providers must work there.
		Select("roles").
		First(c)
	if db.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	if reason := otherPerson(user, providerUser); reason != "" {
		c.Logger().Errorf(
			"auth provider %s: login refused: the user %s has the same provider_id, but %s", providerUser.Provider, user.ID, reason,
		)
		return nil, errors.Unauthorized(auth.MSG_ACCOUNT_OF_OTHER_PERSON)
	}

	return &fs.User{
		ID:               user.ID,
		Username:         user.Username,
		Email:            user.Email,
		Provider:         user.Provider,
		ProviderID:       user.ProviderID,
		ProviderUsername: user.ProviderUsername,
		Active:           user.Active,
		Roles:            user.Roles,
	}, nil
}

// otherPerson tells why a stored account does not belong to the person who signs in.
func otherPerson(user, providerUser *fs.User) string {
	// The columns of MySQL do not distinguish between "a" and "A".
	if user.ProviderID != providerUser.ProviderID {
		return "it differs in upper and lower case or accents"
	}
	// The name of the provider can lead to another issuer than before. Its IDs belong to
	// other people.
	if user.ProviderIssuer != providerUser.ProviderIssuer {
		return "its provider_issuer is \"" + user.ProviderIssuer + "\" and the issuer of the provider is now \"" +
			providerUser.ProviderIssuer + "\""
	}

	return ""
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
