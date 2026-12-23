package authservice

import (
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/jwt"
	"github.com/google/uuid"
)

// RefreshTokenRequest represents the request to refresh a token
type RefreshTokenRequest struct {
	RefreshToken string `json:"refresh_token"`
}

// LocalLoginWrapper wraps the local login to support token generation
func (as *AuthService) LocalLoginWrapper(
	localAuthProvider *auth.LocalProvider,
) func(c fs.Context, payload *auth.LoginData) (*fs.JWTTokens, error) {
	return func(c fs.Context, payload *auth.LoginData) (*fs.JWTTokens, error) {
		if as.IsLocalLoginDisabled() {
			return nil, errors.Forbidden("local login is disabled")
		}
		user, err := localAuthProvider.LocalLogin(c, payload)
		if err != nil {
			return nil, err
		}
		return as.GenerateJWTTokens(c, user)
	}
}

// GenerateJWTTokens creates a session for a user and generates its tokens.
// If refresh token is enabled, it generates both access and refresh tokens.
// Otherwise, it generates only an access token.
func (as *AuthService) GenerateJWTTokens(c fs.Context, user *fs.User) (*fs.JWTTokens, error) {
	session, err := as.createSession(c, as.DB(), user, uuid.Nil)
	if err != nil {
		return nil, err
	}

	return as.generateSessionTokens(c, user, session)
}

// newSession is a session that was just created.
type newSession struct {
	id, familyID                      uuid.UUID
	accessExpiresAt, refreshExpiresAt time.Time
}

// createSession continues the login with the given first session, or starts a new
// login if there is none.
func (as *AuthService) createSession(
	c fs.Context,
	client db.Client,
	user *fs.User,
	familyID uuid.UUID,
) (*newSession, error) {
	now := time.Now()
	accessExpiration := as.GetAccessTokenExpiration()
	accessExpiresAt := now.Add(accessExpiration)

	// Create session in database first to get the session ID
	sessionExpiresAt := accessExpiresAt
	sessionType := fs.SessionTypeAccessToken
	refreshExpiresAt := now.Add(as.GetRefreshTokenExpiration())
	if as.IsRefreshTokenEnabled() {
		sessionType = fs.SessionTypeRefreshToken
		if refreshExpiresAt.After(sessionExpiresAt) {
			sessionExpiresAt = refreshExpiresAt
		}
	}

	// Get device info from User-Agent header, fallback to query param
	deviceInfo := c.Header("User-Agent")
	if deviceInfo == "" {
		deviceInfo = c.Arg("device_info")
	}

	sessionID, err := uuid.NewV7()
	if err != nil {
		c.Logger().Errorf("failed to generate session ID: %v", err)
		return nil, errors.InternalServerError("failed to create session")
	}
	if familyID == uuid.Nil {
		familyID = sessionID
	}

	// Every login adds a session, so remove the ones that are of no use anymore.
	// The sessions without a user are the email tokens that were used.
	if _, err := db.Builder[*fs.Session](client).
		Where(db.In("user_id", []any{user.ID, uuid.Nil})).
		Where(db.LT("expires_at", now)).
		Delete(c); err != nil {
		c.Logger().Errorf("failed to delete expired sessions: %v", err)
	}

	_, err = db.Builder[*fs.Session](client).Create(c, entity.New().
		Set("id", sessionID).
		Set("user_id", user.ID).
		Set("device_info", deviceInfo).
		Set("ip_address", c.IP()).
		Set("last_activity_at", now).
		Set("type", string(sessionType)).
		Set("status", string(fs.SessionStatusActive)).
		Set("family_id", familyID).
		Set("expires_at", sessionExpiresAt),
	)
	if err != nil {
		c.Logger().Errorf("failed to create session: %v", err)
		return nil, errors.InternalServerError("failed to create session")
	}

	return &newSession{sessionID, familyID, accessExpiresAt, refreshExpiresAt}, nil
}

func (as *AuthService) generateSessionTokens(
	c fs.Context,
	user *fs.User,
	session *newSession,
) (_ *fs.JWTTokens, err error) {
	defer func() {
		if err != nil {
			as.deleteSession(c, session.id)
		}
	}()

	accessToken, _, err := jwt.GenerateAccessToken(
		jwt.UserToJwtClaims(user),
		as.AppKey(),
		session.accessExpiresAt,
		jwt.WrapCustomClaimsFunc(c, as.JwtCustomClaimsFunc),
		session.id,
	)
	if err != nil {
		return nil, err
	}

	// If refresh token is not enabled, return only access token
	if !as.IsRefreshTokenEnabled() {
		return &fs.JWTTokens{
			AccessToken:          accessToken,
			AccessTokenExpiresAt: session.accessExpiresAt,
		}, nil
	}

	refreshToken, err := jwt.GenerateRefreshToken(
		user.ID, session.id, as.AppKey(), session.refreshExpiresAt, session.familyID,
	)
	if err != nil {
		return nil, err
	}

	return &fs.JWTTokens{
		AccessToken:           accessToken,
		AccessTokenExpiresAt:  session.accessExpiresAt,
		RefreshToken:          refreshToken,
		RefreshTokenExpiresAt: &session.refreshExpiresAt,
	}, nil
}

// deleteSession deletes a session, which revokes its tokens.
func (as *AuthService) deleteSession(c fs.Context, sessionID uuid.UUID, predicates ...*db.Predicate) {
	if _, err := db.Builder[*fs.Session](as.DB()).
		Where(db.EQ("id", sessionID)).
		Where(predicates...).
		Delete(c); err != nil {
		c.Logger().Errorf("failed to delete session: %v", err)
	}
	as.tokenChecks.remove(sessionID)
}

// replaceSession ends a session and continues the login with a new one. Both or
// neither happen, so that a client can try again after an error.
func (as *AuthService) replaceSession(
	c fs.Context,
	user *fs.User,
	sessionID, familyID uuid.UUID,
) (session *newSession, err error) {
	err = db.WithTx(as.DB(), c, func(tx db.Client) error {
		model, err := tx.Model("session")
		if err != nil {
			return err
		}

		// Only one of the requests with the same refresh token finds it active.
		used, err := model.Mutation().
			Where(db.EQ("id", sessionID), db.EQ("status", string(fs.SessionStatusActive))).
			Update(c, entity.New().Set("status", string(fs.SessionStatusInactive)))
		if err != nil {
			return err
		}
		if used == 0 {
			return errors.Unauthorized("invalid refresh token")
		}

		if _, err := db.Builder[*fs.Session](tx).Where(db.EQ("id", sessionID)).Delete(c); err != nil {
			return err
		}

		session, err = as.createSession(c, tx, user, familyID)
		return err
	})

	return session, err
}

// refreshReuseLeeway is the time in which a refresh token can be used again
// without ending the login. A client repeats a request if it did not get the
// answer, or sends more than one at the same time. It gets no new tokens.
const refreshReuseLeeway = 10 * time.Second

// refreshTokenReused ends the login of a refresh token that was used before. The
// token was probably stolen, and it is not known who has the new one.
func (as *AuthService) refreshTokenReused(c fs.Context, claims *jwt.RefreshTokenClaims) {
	ended, err := db.Builder[*fs.Session](as.DB()).
		Where(db.EQ("family_id", claims.Family())).
		Where(db.EQ("user_id", claims.UserID)).
		Where(db.LT("last_activity_at", time.Now().Add(-refreshReuseLeeway))).
		Delete(c)
	if err != nil {
		c.Logger().Errorf("failed to end the login of a reused refresh token: %v", err)
		return
	}
	if ended > 0 {
		c.Logger().Warn("a refresh token was used again, the login has been ended", map[string]any{"user_id": claims.UserID})
	}
}

// RefreshToken handles the token refresh endpoint
func (as *AuthService) RefreshToken(c fs.Context, req *RefreshTokenRequest) (*fs.JWTTokens, error) {
	if req == nil || req.RefreshToken == "" {
		return nil, errors.BadRequest("refresh token is required")
	}

	// Parse and validate the refresh token
	claims, err := jwt.ParseRefreshToken(req.RefreshToken, as.AppKey())
	if err != nil {
		return nil, err
	}

	// Check if token is expired (this is also checked in ParseRefreshToken, but double-check here)
	if claims.ExpiresAt != nil && claims.ExpiresAt.Before(time.Now()) {
		return nil, errors.Unauthorized("refresh token expired")
	}

	// Check if the session exists in database using session ID
	storedSession, err := db.Builder[*fs.Session](as.DB()).
		Where(db.EQ("id", claims.SessionID)).
		First(c)
	if err != nil {
		if db.IsNotFound(err) {
			as.refreshTokenReused(c, claims)
			return nil, errors.Unauthorized("invalid refresh token")
		}
		c.Logger().Errorf("failed to lookup session: %v", err)
		return nil, errors.InternalServerError("failed to validate token")
	}

	// Check if the session is active
	if storedSession.Status != string(fs.SessionStatusActive) {
		return nil, errors.Unauthorized("session is not active")
	}

	// Check if the stored session is expired
	if storedSession.ExpiresAt != nil && storedSession.ExpiresAt.Before(time.Now()) {
		// Mark session as inactive
		_, _ = db.Builder[*fs.Session](as.DB()).
			Where(db.EQ("id", storedSession.ID)).
			Update(c, entity.New().Set("status", string(fs.SessionStatusInactive)))
		return nil, errors.Unauthorized("refresh token expired")
	}

	// Verify user ID matches
	if storedSession.UserID != claims.UserID {
		return nil, errors.Unauthorized("invalid refresh token")
	}

	// Get the user
	user, err := db.Builder[*fs.User](as.DB()).
		Where(db.EQ("id", claims.UserID)).
		Select("id", "username", "email", "provider", "provider_id", "provider_username", "active", "roles").
		First(c)
	if err != nil {
		if db.IsNotFound(err) {
			return nil, errors.Unauthorized("user not found")
		}
		return nil, errors.InternalServerError("failed to get user")
	}

	// Check if user is active
	if !user.Active {
		return nil, errors.Unauthorized("user is inactive")
	}

	// Replace the old session (token rotation for security)
	previousTokens := as.tokenChecks.ofSession(storedSession.ID)
	session, err := as.replaceSession(c, user, storedSession.ID, claims.Family())
	if err != nil {
		if errors.Is(err, errors.Unauthorized()) {
			return nil, err
		}
		c.Logger().Errorf("failed to replace session: %v", err)
		return nil, errors.InternalServerError("failed to validate token")
	}

	// Generate new token pair
	tokens, err := as.generateSessionTokens(c, user, session)
	if err != nil {
		return nil, err
	}

	// Requests that are already on their way still use the old access token.
	as.tokenChecks.restore(previousTokens, as.tokenCheckTTL())

	return tokens, nil
}

// Logout ends the session of the access token and of the refresh token
func (as *AuthService) Logout(c fs.Context, req *RefreshTokenRequest) (bool, error) {
	if sessionID, ok := c.Local(localSessionID).(uuid.UUID); ok {
		as.deleteSession(c, sessionID)
	}

	// The refresh token is optional: it usually belongs to the same session
	if req == nil || req.RefreshToken == "" {
		return true, nil
	}

	// Parse the refresh token to get the session ID
	claims, err := jwt.ParseRefreshToken(req.RefreshToken, as.AppKey())
	if err != nil {
		return true, errors.Unauthorized("invalid refresh token")
	}

	// Delete the session from database using session ID
	as.deleteSession(c, claims.SessionID, db.EQ("user_id", claims.UserID))

	return true, nil
}

// LogoutAll invalidates all sessions for the current user
func (as *AuthService) LogoutAll(c fs.Context, _ any) (bool, error) {
	user := c.User()
	if user == nil {
		return false, errors.Unauthorized("user not authenticated")
	}

	// Delete all sessions for this user
	if _, err := db.Builder[*fs.Session](as.DB()).
		Where(db.EQ("user_id", user.ID)).
		Delete(c); err != nil {
		c.Logger().Errorf("failed to delete all sessions: %v", err)
		return false, errors.InternalServerError("failed to logout from all sessions")
	}

	// Tokens without a session are revoked by their time of issue, which has a
	// precision of one second.
	if _, err := db.Builder[*fs.User](as.DB()).
		Where(db.EQ("id", user.ID)).
		Update(c, entity.New().Set("tokens_valid_after", time.Now().Truncate(time.Second))); err != nil {
		c.Logger().Errorf("failed to revoke access tokens: %v", err)
		return false, errors.InternalServerError("failed to logout from all sessions")
	}
	as.tokenChecks.remove(user.ID)

	return true, nil
}

// CleanupExpiredSessions removes expired sessions from the database
func (as *AuthService) CleanupExpiredSessions(c fs.Context) (int, error) {
	result, err := db.Builder[*fs.Session](as.DB()).
		Where(db.LT("expires_at", time.Now())).
		Delete(c)
	if err != nil {
		return 0, err
	}
	return result, nil
}
