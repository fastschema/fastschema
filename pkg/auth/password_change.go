package auth

import (
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

// ChangePassword changes the password of the user who is signed in. As with every
// change of a password, all sessions of the user end, the current one too.
func (la *LocalProvider) ChangePassword(c fs.Context, payload *ChangePasswordRequest) (bool, error) {
	authUser := c.User()
	if authUser == nil {
		return false, errors.Unauthorized()
	}
	if payload == nil || payload.CurrentPassword == "" {
		return false, errors.UnprocessableEntity(MSG_INCORRECT_PASSWORD)
	}
	if payload.NewPassword == "" || payload.NewPassword != payload.ConfirmPassword {
		return false, errors.UnprocessableEntity(MSG_PASSWORDS_NOT_EQUAL)
	}

	user, err := la.reauthenticate(c, authUser.ID, payload.CurrentPassword, MSG_NO_LOCAL_ACCOUNT)
	if err != nil {
		return false, err
	}

	if _, err := db.Builder[*fs.User](la.db()).
		Where(db.EQ("id", user.ID)).
		Update(c, entity.New().Set("password", payload.NewPassword)); err != nil {
		c.Logger().Error(err)
		return false, saveUserError(err)
	}

	return true, nil
}

// saveUserError returns the error for a user that can't be saved. Only the broken rules
// of fields are not a secret.
func saveUserError(err error) error {
	if invalid := schema.AsValidationError(err); invalid != nil {
		return invalid
	}

	return ERR_SAVE_USER
}

// reauthenticate checks the current password of the user before a sensitive change.
// The message is the error for accounts of other providers, which have no password.
func (la *LocalProvider) reauthenticate(
	c fs.Context,
	userID uuid.UUID,
	password, onlyLocalMessage string,
) (*fs.User, error) {
	// The hash of the password is removed from results by default.
	c.Local("keeppassword", "true")
	user, err := db.Builder[*fs.User](la.db()).
		Where(db.EQ("id", userID)).
		Select("id", "email", "password", "provider", "username").
		First(c)
	if err != nil {
		if db.IsNotFound(err) {
			return nil, errors.Unauthorized()
		}
		c.Logger().Error(err)
		return nil, errors.InternalServerError(MSG_CHECKING_USER_ERROR)
	}

	if user.Provider != ProviderLocal {
		return nil, errors.BadRequest(onlyLocalMessage)
	}

	if err := la.rateLimiter.take(c, rateLimitLogin, user.ID.String()); err != nil {
		return nil, err
	}
	if err := utils.CheckHash(password, user.Password); err != nil {
		return nil, errors.UnprocessableEntity(MSG_INCORRECT_PASSWORD)
	}
	la.rateLimiter.reset(c, rateLimitLogin, user.ID.String())

	return user, nil
}
