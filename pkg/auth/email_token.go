package auth

import (
	"context"
	"fmt"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
)

// errEmailTokenUsed is a plain error because errors.Is does not tell two client
// errors with the same status apart.
var errEmailTokenUsed = fmt.Errorf("email token has already been used")

// emailToken is a valid activation or recovery token that was sent by email.
type emailToken struct {
	userID uuid.UUID
	exp    time.Time
}

// sessionID identifies the token in the sessions table. It is derived from the
// decrypted data because the same token can be written in more than one way.
func (t *emailToken) sessionID() uuid.UUID {
	return uuid.NewSHA1(t.userID, fmt.Appendf(nil, "email_token:%d", t.exp.UnixMicro()))
}

// parseEmailToken validates a token for the given purpose. An expired token is
// returned together with ERR_TOKEN_EXPIRED. It does not check if the token has
// been used: see checkEmailTokenUnused and useEmailToken.
//
// Tokens without a purpose are rejected. That includes links that were sent
// before tokens had one and tokens made with utils.CreateConfirmationToken.
func (la *LocalProvider) parseEmailToken(token string, purpose utils.TokenPurpose) (*emailToken, error) {
	if token == "" {
		return nil, ERR_INVALID_TOKEN
	}

	data, err := utils.ParseConfirmationToken(token, la.appKey())
	if err != nil || data.Purpose != purpose {
		return nil, ERR_INVALID_TOKEN
	}

	parsed := &emailToken{userID: data.UserID, exp: time.UnixMicro(data.Exp)}
	if time.Now().After(parsed.exp) {
		return parsed, ERR_TOKEN_EXPIRED
	}

	return parsed, nil
}

func isEmailTokenUsed(c context.Context, client db.Client, token *emailToken) (bool, error) {
	count, err := db.Builder[*fs.Session](client).Where(db.EQ("id", token.sessionID())).Count(c)
	return count > 0, err
}

// isRecoveryOutdated reports whether the password has changed since the link was
// sent. More than one link can be sent, and the others must not work anymore.
func isRecoveryOutdated(c context.Context, client db.Client, token *emailToken) (bool, error) {
	user, err := db.Builder[*fs.User](client).
		Where(db.EQ("id", token.userID)).
		Select("id", "tokens_valid_after").
		First(c)
	if err != nil {
		return false, err
	}

	issuedAt := token.exp.Add(-utils.ConfirmationTokenLifetime)
	return user.TokensValidAfter != nil && issuedAt.Before(*user.TokensValidAfter), nil
}

func (la *LocalProvider) checkEmailTokenUnused(c fs.Context, token *emailToken) error {
	used, err := isEmailTokenUsed(c, la.db(), token)
	if err != nil {
		c.Logger().Errorf("error checking email token: %v", err)
		return errors.InternalServerError(MSG_CHECKING_USER_ERROR)
	}
	if used {
		return ERR_INVALID_TOKEN
	}

	return nil
}

// useEmailToken updates the user of the token and marks the token as used, both
// or neither. The primary key of the session makes a concurrent use fail.
//
// The session does not belong to the user. Otherwise removing the sessions of
// the user, for example to log out from all devices, would make the token usable
// again.
func (la *LocalProvider) useEmailToken(
	c fs.Context,
	token *emailToken,
	sessionType fs.SessionType,
	changes *entity.Entity,
) error {
	return db.WithTx(la.db(), c, func(tx db.Client) error {
		used, err := isEmailTokenUsed(c, tx, token)
		if err != nil {
			return err
		}
		if used {
			return errEmailTokenUsed
		}
		if sessionType == fs.SessionTypeRecovery {
			outdated, err := isRecoveryOutdated(c, tx, token)
			if err != nil {
				return err
			}
			if outdated {
				return errEmailTokenUsed
			}
		}

		if _, err := db.Builder[*fs.Session](tx).Create(c, entity.New().
			Set("id", token.sessionID()).
			Set("user_id", uuid.Nil).
			Set("type", string(sessionType)).
			Set("status", string(fs.SessionStatusInactive)).
			Set("ip_address", c.IP()).
			Set("expires_at", token.exp).
			Set("last_activity_at", time.Now()),
		); err != nil {
			return err
		}

		_, err = db.Builder[*fs.User](tx).Where(db.EQ("id", token.userID)).Update(c, changes)
		return err
	})
}
