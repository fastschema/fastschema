package authservice

import (
	"fmt"
	"net/http"
	"time"

	"entgo.io/ent/dialect/sql"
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
	var session *newSession
	err := db.WithTx(as.DB(), c, func(tx db.Client) error {
		stored, err := lockUser(c, tx, user)
		if err != nil {
			return err
		}
		// The password can have changed after the login checked it.
		if user.Password != "" && (stored == nil || user.Password != stored.Password) {
			return errors.UnprocessableEntity(auth.MSG_INVALID_LOGIN_OR_PASSWORD)
		}

		session, err = as.createSession(c, tx, user, uuid.Nil)
		return err
	})
	if err != nil {
		if isClientError(err) {
			return nil, err
		}
		c.Logger().Errorf("failed to create session: %v", err)
		return nil, errors.InternalServerError("failed to create session")
	}
	as.deleteExpiredSessions(c, user.ID)

	return as.generateSessionTokens(c, user, session)
}

// lockUser reads the user of a new session again and locks it until the transaction
// ends. A change of the password updates the user before it deletes the sessions, so
// it either deletes the new session too, or it is visible here. The lock has to be
// the first statement of the transaction: MySQL reads the state of the first query.
// The result is nil if there is no such user.
func lockUser(c fs.Context, tx db.Client, user *fs.User) (*fs.User, error) {
	userSchema, err := tx.SchemaBuilder().Schema("user")
	if err != nil {
		return nil, err
	}
	// SQLite has no SELECT ... FOR UPDATE, but every database locks an updated row.
	query, args := sql.Dialect(tx.Dialect()).Update(userSchema.Namespace).
		Set("active", sql.ExprFunc(func(b *sql.Builder) { b.Ident("active") })).
		Where(sql.EQ("id", user.ID)).
		Query()
	if _, err := tx.Exec(c, query, args...); err != nil {
		return nil, err
	}

	fields := []string{"id", "active", "tokens_valid_after"}
	if user.Password != "" {
		c.Local("keeppassword", "true")
		fields = append(fields, "password")
	}
	stored, err := db.Builder[*fs.User](tx).Where(db.EQ("id", user.ID)).Select(fields...).First(c)
	if db.IsNotFound(err) {
		return nil, nil
	}

	return stored, err
}

// isClientError reports whether the error is an answer for the client.
func isClientError(err error) bool {
	var e *errors.Error
	return errors.As(err, &e) && (e.Status == http.StatusUnauthorized || e.Status == http.StatusUnprocessableEntity)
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
		return nil, err
	}
	if familyID == uuid.Nil {
		familyID = sessionID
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
		return nil, err
	}

	return &newSession{sessionID, familyID, accessExpiresAt, refreshExpiresAt}, nil
}

// deleteExpiredSessions removes the sessions that are of no use anymore, because
// every login adds one. The sessions without a user are used email tokens. It is not
// part of the transaction of a login, which would have to wait for other logins.
func (as *AuthService) deleteExpiredSessions(c fs.Context, userID uuid.UUID) {
	if _, err := db.Builder[*fs.Session](as.DB()).
		Where(db.In("user_id", []any{userID, uuid.Nil})).
		Where(db.LT("expires_at", time.Now())).
		Delete(c); err != nil {
		c.Logger().Errorf("failed to delete expired sessions: %v", err)
	}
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
	claims *jwt.RefreshTokenClaims,
) (session *newSession, err error) {
	err = db.WithTx(as.DB(), c, func(tx db.Client) error {
		stored, err := lockUser(c, tx, user)
		if err != nil {
			return err
		}
		if stored == nil || !stored.Active {
			return errors.Unauthorized("user is inactive")
		}
		// The sessions are deleted after the user was updated.
		if stored.TokensValidAfter != nil && claims.IssuedAt != nil &&
			claims.IssuedAt.Unix() < stored.TokensValidAfter.Unix() {
			return errors.Unauthorized("invalid refresh token")
		}

		model, err := tx.Model("session")
		if err != nil {
			return err
		}

		// Only one of the requests with the same refresh token finds it active.
		used, err := model.Mutation().
			Where(db.EQ("id", claims.SessionID), db.EQ("status", string(fs.SessionStatusActive))).
			Update(c, entity.New().Set("status", string(fs.SessionStatusInactive)))
		if err != nil {
			return err
		}
		if used == 0 {
			return errSessionReplaced
		}

		if _, err := db.Builder[*fs.Session](tx).Where(db.EQ("id", claims.SessionID)).Delete(c); err != nil {
			return err
		}

		session, err = as.createSession(c, tx, user, claims.Family())
		return err
	})

	return session, err
}

var errSessionReplaced = fmt.Errorf("the session does not exist anymore")

// refreshReuseLeeway is the time in which a refresh token can be used again
// without ending the login. A client repeats a request if it did not get the
// answer, or sends more than one at the same time. It gets no new tokens.
const refreshReuseLeeway = 10 * time.Second

// refreshTokenReused returns the error for a refresh token without a session. After
// the leeway it also ends the login: the token was probably stolen, and it is not
// known who has the new one.
func (as *AuthService) refreshTokenReused(c fs.Context, claims *jwt.RefreshTokenClaims) error {
	login := []*db.Predicate{db.EQ("family_id", claims.Family()), db.EQ("user_id", claims.UserID)}
	leeway := time.Now().Add(-refreshReuseLeeway)
	ended, err := db.Builder[*fs.Session](as.DB()).Where(login...).Where(db.LT("last_activity_at", leeway)).Delete(c)
	if err != nil {
		c.Logger().Errorf("failed to end the login of a reused refresh token: %v", err)
		return errors.InternalServerError("failed to validate token")
	}
	if ended > 0 {
		c.Logger().Warn("a refresh token was used again, the login has been ended", map[string]any{"user_id": claims.UserID})
		return errors.Unauthorized("invalid refresh token")
	}

	// Clients such as the dashboard forget their tokens after a 4xx. These can already
	// be the new ones if two tabs of a browser refresh at the same time.
	replaced, err := db.Builder[*fs.Session](as.DB()).Where(login...).Count(c)
	if err != nil {
		c.Logger().Errorf("failed to lookup the login of a refresh token: %v", err)
		return errors.InternalServerError("failed to validate token")
	}
	if replaced > 0 {
		return errors.ServiceUnavailable("the tokens have just been refreshed by another request, try again with the current tokens")
	}

	return errors.Unauthorized("invalid refresh token")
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
			return nil, as.refreshTokenReused(c, claims)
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
	session, err := as.replaceSession(c, user, claims)
	if err != nil {
		if errors.Is(err, errSessionReplaced) {
			return nil, as.refreshTokenReused(c, claims)
		}
		if isClientError(err) {
			return nil, err
		}
		c.Logger().Errorf("failed to replace session: %v", err)
		return nil, errors.InternalServerError("failed to validate token")
	}
	as.deleteExpiredSessions(c, user.ID)

	// Generate new token pair
	tokens, err := as.generateSessionTokens(c, user, session)
	if err != nil {
		return nil, err
	}

	// Requests that are already on their way still use the old access token.
	as.tokenChecks.restore(previousTokens, as.tokenCheckTTL())

	return tokens, nil
}

// logoutRequest is Logout for requests, whose body is optional. A client that sends
// none must not stay logged in.
func (as *AuthService) logoutRequest(c fs.Context, _ any) (bool, error) {
	body, err := c.Body()
	if err != nil {
		return false, errors.BadRequest(err.Error())
	}
	if len(body) == 0 {
		return as.Logout(c, nil)
	}

	req := &RefreshTokenRequest{}
	if err := c.Bind(req); err != nil {
		return false, errors.BadRequest(err.Error())
	}

	return as.Logout(c, req)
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
	if user.IsAPIKey() {
		return false, errors.Forbidden("API keys have no sessions")
	}

	// The user is updated first, which makes a refresh at the same time wait: its new
	// session would not be deleted.
	if err := db.WithTx(as.DB(), c, func(tx db.Client) error {
		// Tokens without a session are revoked by their time of issue, which has a
		// precision of one second.
		if _, err := db.Builder[*fs.User](tx).
			Where(db.EQ("id", user.ID)).
			Update(c, entity.New().Set("tokens_valid_after", time.Now().Truncate(time.Second))); err != nil {
			return fmt.Errorf("failed to revoke access tokens: %w", err)
		}

		_, err := db.Builder[*fs.Session](tx).Where(db.EQ("user_id", user.ID)).Delete(c)
		return err
	}); err != nil {
		c.Logger().Errorf("failed to delete all sessions: %v", err)
		return false, errors.InternalServerError("failed to logout from all sessions")
	}
	as.tokenChecks.remove(user.ID)

	return true, nil
}
