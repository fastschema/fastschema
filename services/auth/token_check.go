package authservice

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

const (
	defaultTokenCheckCache = 30 * time.Second
	maxTokenChecks         = 50_000

	localSessionID    = "session_id"
	localUserInactive = "user_inactive"
	localTokenKey     = "token_check_key"
)

// tokenState is what the database says about an access token.
type tokenState uint8

const (
	tokenRevoked tokenState = iota
	tokenUserInactive
	tokenValid
)

type tokenCheckKey struct {
	userID    uuid.UUID
	sessionID uuid.UUID // zero for tokens without a session
	issuedAt  int64
	// login is set if any session of the login counts. A refresh replaces the
	// session, and sessionID is the first one then.
	login bool
}

type tokenCheck struct {
	state     tokenState
	roleIDs   []uuid.UUID // of the user
	expiresAt time.Time
}

// currentRoles returns the roles of the token that the user still has. A role
// that was added after the login needs a new token.
func (tc tokenCheck) currentRoles(tokenRoleIDs []uuid.UUID) []uuid.UUID {
	return utils.Filter(tokenRoleIDs, func(id uuid.UUID) bool {
		return slices.Contains(tc.roleIDs, id)
	})
}

// tokenChecks caches the checks of access tokens, so that not every request has
// to query the database.
type tokenChecks struct {
	mu      sync.Mutex
	entries map[tokenCheckKey]tokenCheck
	// version changes with every removal. A check that started before a removal
	// may have read outdated data and is not stored.
	version uint64
}

func (tc *tokenChecks) get(key tokenCheckKey) (check tokenCheck, version uint64, ok bool) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	entry, ok := tc.entries[key]
	if ok && time.Now().After(entry.expiresAt) {
		delete(tc.entries, key)
		ok = false
	}

	return entry, tc.version, ok
}

func (tc *tokenChecks) set(key tokenCheckKey, check tokenCheck, ttl time.Duration, version uint64) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if ttl <= 0 || version != tc.version {
		return
	}

	now := time.Now()
	if len(tc.entries) >= maxTokenChecks {
		for key, entry := range tc.entries {
			if now.After(entry.expiresAt) {
				delete(tc.entries, key)
			}
		}
	}
	if tc.entries == nil || len(tc.entries) >= maxTokenChecks {
		tc.entries = make(map[tokenCheckKey]tokenCheck)
	}

	check.expiresAt = now.Add(ttl)
	tc.entries[key] = check
}

// remove forgets the checks of a user or a session.
func (tc *tokenChecks) remove(ids ...uuid.UUID) {
	if len(ids) == 0 {
		return
	}

	tc.mu.Lock()
	defer tc.mu.Unlock()
	tc.version++
	for key := range tc.entries {
		for _, id := range ids {
			if id != uuid.Nil && (key.userID == id || key.sessionID == id) {
				delete(tc.entries, key)
				break
			}
		}
	}
}

// clear forgets all checks.
func (tc *tokenChecks) clear() {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	tc.version++
	tc.entries = nil
}

// ofSession returns the checks of the valid tokens of a session that are in use.
func (tc *tokenChecks) ofSession(sessionID uuid.UUID) map[tokenCheckKey]tokenCheck {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	checks := map[tokenCheckKey]tokenCheck{}
	for key, entry := range tc.entries {
		if key.sessionID == sessionID && !key.login && entry.state == tokenValid {
			checks[key] = entry
		}
	}

	return checks
}

// restore lets tokens be used for a while after their session was replaced.
func (tc *tokenChecks) restore(checks map[tokenCheckKey]tokenCheck, ttl time.Duration) {
	for key, check := range checks {
		_, version, _ := tc.get(key)
		tc.set(key, check, ttl, version)
	}
}

// tokenCheckTTL returns how long a check of an access token is reused.
func (as *AuthService) tokenCheckTTL() time.Duration {
	if config := as.AppConfig(); config != nil && config.AuthConfig != nil && config.AuthConfig.TokenCheckCache != 0 {
		return time.Duration(config.AuthConfig.TokenCheckCache) * time.Second
	}

	return defaultTokenCheckCache
}

// checkToken returns the state of an access token with a valid signature.
func (as *AuthService) checkToken(c context.Context, claims *fs.UserJwtClaims) (tokenCheck, error) {
	return as.checkTokenKey(c, newTokenCheckKey(claims))
}

func newTokenCheckKey(claims *fs.UserJwtClaims) tokenCheckKey {
	key := tokenCheckKey{userID: claims.User.ID}
	if claims.SessionID != nil {
		key.sessionID = *claims.SessionID
	}
	if claims.IssuedAt != nil {
		key.issuedAt = claims.IssuedAt.Unix()
	}

	return key
}

func (as *AuthService) checkTokenKey(c context.Context, key tokenCheckKey) (tokenCheck, error) {
	check, version, ok := as.tokenChecks.get(key)
	if ok {
		return check, nil
	}

	check, err := as.loadTokenState(c, key)
	if err != nil {
		return tokenCheck{}, err
	}

	as.tokenChecks.set(key, check, as.tokenCheckTTL(), version)
	return check, nil
}

func (as *AuthService) loadTokenState(c context.Context, key tokenCheckKey) (tokenCheck, error) {
	user, err := db.Builder[*fs.User](as.DB()).
		Where(db.EQ("id", key.userID)).
		Select("id", "active", "tokens_valid_after", "roles").
		First(c)
	if err != nil {
		if db.IsNotFound(err) {
			return tokenCheck{state: tokenRevoked}, nil
		}
		return tokenCheck{}, err
	}

	if !user.Active {
		return tokenCheck{state: tokenUserInactive}, nil
	}

	// Tokens of older versions have no time of issue: they are all revoked.
	if user.TokensValidAfter != nil && key.issuedAt < user.TokensValidAfter.Unix() {
		return tokenCheck{state: tokenRevoked}, nil
	}

	valid := tokenCheck{state: tokenValid, roleIDs: utils.Map(user.Roles, func(role *fs.Role) uuid.UUID {
		return role.ID
	})}
	if key.sessionID == uuid.Nil {
		return valid, nil
	}

	session := db.EQ("id", key.sessionID)
	if key.login {
		session = db.And(
			db.Or(session, db.EQ("family_id", key.sessionID)),
			db.GT("expires_at", time.Now()),
		)
	}

	sessions, err := db.Builder[*fs.Session](as.DB()).
		Where(session).
		Where(db.EQ("user_id", key.userID)).
		Where(db.EQ("status", string(fs.SessionStatusActive))).
		Count(c)
	if err != nil || sessions == 0 {
		return tokenCheck{}, err
	}

	return valid, nil
}

// TokenUpdateHook makes changes of users and sessions effective at once on this
// instance. Other instances follow when their cached checks expire.
func (as *AuthService) TokenUpdateHook(
	ctx context.Context,
	s *schema.Schema,
	_ *[]*db.Predicate,
	updateData *entity.Entity,
	originalEntities []*entity.Entity,
	_ int,
) error {
	if s.Name == "user" && changesPassword(updateData) {
		if err := as.endSessions(ctx, originalEntities); err != nil {
			return err
		}
	}

	as.forgetTokenChecks(ctx, s, originalEntities)
	return nil
}

// PasswordChangeHook revokes the access tokens of a user whose password changes.
// TokenUpdateHook ends the sessions.
func (as *AuthService) PasswordChangeHook(
	_ context.Context,
	s *schema.Schema,
	_ *[]*db.Predicate,
	updateData *entity.Entity,
) error {
	if s.Name == "user" && changesPassword(updateData) {
		// The time of issue of a token has a precision of one second.
		updateData.Set("tokens_valid_after", time.Now().Truncate(time.Second))
	}

	return nil
}

func changesPassword(updateData *entity.Entity) bool {
	if updateData == nil {
		return false
	}

	for _, data := range []any{updateData, updateData.Get("$set"), updateData.Get("$expr")} {
		if e, ok := data.(*entity.Entity); ok && e != nil && e.Get("password") != nil {
			return true
		}
	}

	return false
}

// endSessions also removes the codes that were requested before.
func (as *AuthService) endSessions(ctx context.Context, users []*entity.Entity) error {
	if len(users) == 0 {
		return nil
	}

	client := db.TxFromContext(ctx)
	if client == nil {
		client = as.DB()
	}

	_, err := db.Builder[*fs.Session](client).
		Where(db.In("user_id", utils.Map(users, func(user *entity.Entity) any { return user.ID() }))).
		Delete(ctx)
	if err != nil {
		return fmt.Errorf("failed to end the sessions of a user: %w", err)
	}

	return nil
}

// TokenDeleteHook is TokenUpdateHook for deleted users and sessions.
func (as *AuthService) TokenDeleteHook(
	ctx context.Context,
	s *schema.Schema,
	_ *[]*db.Predicate,
	originalEntities []*entity.Entity,
	_ int,
) error {
	as.forgetTokenChecks(ctx, s, originalEntities)
	return nil
}

func (as *AuthService) forgetTokenChecks(ctx context.Context, s *schema.Schema, entities []*entity.Entity) {
	// Until a transaction is committed, other requests still read the old data.
	db.AfterCommit(ctx, func() { as.removeTokenChecks(s, entities) })
}

func (as *AuthService) removeTokenChecks(s *schema.Schema, entities []*entity.Entity) {
	// The users who lose a role with this change are not known.
	if s.Name == "role" || s.IsJunctionSchema {
		as.tokenChecks.clear()
		return
	}

	if s.Name != "user" && s.Name != "session" && s.Name != fs.APIKeySchema {
		return
	}

	ids := make([]uuid.UUID, 0, len(entities))
	for _, e := range entities {
		if id, ok := e.ID().(uuid.UUID); ok {
			ids = append(ids, id)
		}
		if id, ok := e.Get("family_id").(uuid.UUID); ok {
			ids = append(ids, id)
		}
	}
	if s.Name == fs.APIKeySchema {
		as.forgetAPIKeys(ids...)
		return
	}
	as.tokenChecks.remove(ids...)
}
