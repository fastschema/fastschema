package auth

import (
	"context"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
)

// takeOTPAttempt counts an attempt before the code is verified. It reports false
// if another request has taken the same attempt, so requests that are sent at
// the same time cannot verify more codes than allowed.
func takeOTPAttempt(c context.Context, client db.Client, session *fs.Session) (bool, error) {
	model, err := client.Model("session")
	if err != nil {
		return false, err
	}

	attempts := db.EQ("otp_attempts", session.OTPAttempts)
	if session.OTPAttempts == 0 {
		attempts = db.Or(attempts, db.Null("otp_attempts", true))
	}

	affected, err := model.Mutation().
		Where(
			db.EQ("id", session.ID),
			db.EQ("status", string(fs.SessionStatusPendingOTP)),
			attempts,
		).
		Update(c, entity.New().Set("otp_attempts", session.OTPAttempts+1))
	return affected > 0, err
}

// useOTPSession ends a session whose code was verified. It reports false if
// another request has already used the code, which removes the hash. The status
// does not tell, because a request without an attempt left makes the session
// inactive while the last attempt may still be in progress.
func useOTPSession(c context.Context, client db.Client, session *fs.Session, deleteSession bool) (bool, error) {
	model, err := client.Model("session")
	if err != nil {
		return false, err
	}

	mutation := model.Mutation().Where(db.EQ("id", session.ID), db.EQ("otp_hash", session.OTPHash))
	if deleteSession {
		affected, err := mutation.Delete(c)
		return affected > 0, err
	}

	affected, err := mutation.Update(c, entity.New().
		Set("status", string(fs.SessionStatusVerified)).
		Set("otp_hash", ""))
	return affected > 0, err
}
