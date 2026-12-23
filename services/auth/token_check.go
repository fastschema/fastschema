package authservice

import (
	"context"
	"sync"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

const (
	defaultTokenCheckCache = 30 * time.Second
	maxTokenChecks         = 50_000

	localSessionID    = "session_id"
	localUserInactive = "user_inactive"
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
}

type tokenCheck struct {
	state     tokenState
	expiresAt time.Time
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

func (tc *tokenChecks) get(key tokenCheckKey) (state tokenState, version uint64, ok bool) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	entry, ok := tc.entries[key]
	if ok && time.Now().After(entry.expiresAt) {
		delete(tc.entries, key)
		ok = false
	}

	return entry.state, tc.version, ok
}

func (tc *tokenChecks) set(key tokenCheckKey, state tokenState, ttl time.Duration, version uint64) {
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

	tc.entries[key] = tokenCheck{state: state, expiresAt: now.Add(ttl)}
}

// remove forgets the checks of a user or a session.
func (tc *tokenChecks) remove(ids ...uuid.UUID) {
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

// ofSession returns the valid tokens of a session that are in use.
func (tc *tokenChecks) ofSession(sessionID uuid.UUID) (keys []tokenCheckKey) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	for key, entry := range tc.entries {
		if key.sessionID == sessionID && entry.state == tokenValid {
			keys = append(keys, key)
		}
	}

	return keys
}

// restore lets tokens be used for a while after their session was replaced.
func (tc *tokenChecks) restore(keys []tokenCheckKey, ttl time.Duration) {
	for _, key := range keys {
		_, version, _ := tc.get(key)
		tc.set(key, tokenValid, ttl, version)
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
func (as *AuthService) checkToken(c context.Context, claims *fs.UserJwtClaims) (tokenState, error) {
	key := tokenCheckKey{userID: claims.User.ID}
	if claims.SessionID != nil {
		key.sessionID = *claims.SessionID
	}
	if claims.IssuedAt != nil {
		key.issuedAt = claims.IssuedAt.Unix()
	}

	state, version, ok := as.tokenChecks.get(key)
	if ok {
		return state, nil
	}

	state, err := as.loadTokenState(c, key)
	if err != nil {
		return tokenRevoked, err
	}

	as.tokenChecks.set(key, state, as.tokenCheckTTL(), version)
	return state, nil
}

func (as *AuthService) loadTokenState(c context.Context, key tokenCheckKey) (tokenState, error) {
	user, err := db.Builder[*fs.User](as.DB()).
		Where(db.EQ("id", key.userID)).
		Select("id", "active", "tokens_valid_after").
		First(c)
	if err != nil {
		if db.IsNotFound(err) {
			return tokenRevoked, nil
		}
		return tokenRevoked, err
	}

	if !user.Active {
		return tokenUserInactive, nil
	}

	// Tokens of older versions have no time of issue: they are all revoked.
	if user.TokensValidAfter != nil && key.issuedAt < user.TokensValidAfter.Unix() {
		return tokenRevoked, nil
	}

	if key.sessionID == uuid.Nil {
		return tokenValid, nil
	}

	sessions, err := db.Builder[*fs.Session](as.DB()).
		Where(db.EQ("id", key.sessionID)).
		Where(db.EQ("user_id", key.userID)).
		Where(db.EQ("status", string(fs.SessionStatusActive))).
		Count(c)
	if err != nil || sessions == 0 {
		return tokenRevoked, err
	}

	return tokenValid, nil
}

// TokenUpdateHook makes changes of users and sessions effective at once on this
// instance. Other instances follow when their cached checks expire.
func (as *AuthService) TokenUpdateHook(
	_ context.Context,
	s *schema.Schema,
	_ *[]*db.Predicate,
	_ *entity.Entity,
	originalEntities []*entity.Entity,
	_ int,
) error {
	as.forgetTokenChecks(s, originalEntities)
	return nil
}

// TokenDeleteHook is TokenUpdateHook for deleted users and sessions.
func (as *AuthService) TokenDeleteHook(
	_ context.Context,
	s *schema.Schema,
	_ *[]*db.Predicate,
	originalEntities []*entity.Entity,
	_ int,
) error {
	as.forgetTokenChecks(s, originalEntities)
	return nil
}

func (as *AuthService) forgetTokenChecks(s *schema.Schema, entities []*entity.Entity) {
	if s.Name != "user" && s.Name != "session" {
		return
	}

	ids := make([]uuid.UUID, 0, len(entities))
	for _, e := range entities {
		if id, ok := e.ID().(uuid.UUID); ok {
			ids = append(ids, id)
		}
	}
	as.tokenChecks.remove(ids...)
}
