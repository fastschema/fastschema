package authservice

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/google/uuid"
)

const (
	// Requests with unknown keys make the store load the keys at most this often.
	minAPIKeyLoadInterval = time.Second
	maxAPIKeyLoadInterval = 30 * time.Second
	// They take at most a twentieth of the time if there are many keys.
	apiKeyLoadFactor = 20
)

// apiKeyState is what the database says about a usable key.
type apiKeyState struct {
	id        uuid.UUID
	hash      string
	creatorID uuid.UUID
	roleIDs   []uuid.UUID
	expiresAt time.Time
	lastUsed  time.Time
	checkedAt time.Time
}

// apiKeyStore keeps all usable keys in memory. A key that is not there is unknown,
// expired or revoked, or another instance has just created it. The keys are loaded
// again to find out, but not for every request: anyone can send random keys.
type apiKeyStore struct {
	// load returns the usable keys that match, by their public part.
	load func(ctx context.Context, predicates ...*db.Predicate) (map[string]apiKeyState, error)

	loading sync.Mutex // held while all keys are loaded

	mu       sync.Mutex
	keys     map[string]apiKeyState
	nextLoad time.Time
	loadErr  error
	// version changes when keys change on this instance. Keys that were read before
	// that may be outdated and are not stored.
	version uint64
}

// find returns the usable key with the ID. A key that was checked within the ttl is
// not checked again.
func (s *apiKeyStore) find(ctx context.Context, id string, ttl time.Duration) (apiKeyState, bool, error) {
	s.mu.Lock()
	key, ok := s.keys[id]
	version := s.version
	s.mu.Unlock()

	if !ok {
		return s.findNew(ctx, id)
	}
	if time.Since(key.checkedAt) < ttl {
		return key, true, nil
	}

	keys, err := s.load(ctx, db.EQ("key_id", id))
	if err != nil {
		return apiKeyState{}, false, err
	}

	key, ok = keys[id]
	s.mu.Lock()
	defer s.mu.Unlock()
	if version == s.version {
		if ok {
			s.keys[id] = key
		} else {
			delete(s.keys, id)
		}
	}

	return key, ok, nil
}

func (s *apiKeyStore) findNew(ctx context.Context, id string) (key apiKeyState, ok bool, err error) {
	s.loading.Lock()
	defer s.loading.Unlock()

	// The keys can change while they are loaded.
	for range 3 {
		s.mu.Lock()
		key, ok = s.keys[id]
		err = s.loadErr
		version := s.version
		wait := time.Now().Before(s.nextLoad)
		s.mu.Unlock()

		if ok {
			return key, true, nil
		}
		if wait {
			return apiKeyState{}, false, err
		}

		start := time.Now()
		var keys map[string]apiKeyState
		keys, err = s.load(ctx)
		pause := min(max(apiKeyLoadFactor*time.Since(start), minAPIKeyLoadInterval), maxAPIKeyLoadInterval)
		key, ok = keys[id]

		s.mu.Lock()
		current := version == s.version
		if current {
			s.nextLoad, s.loadErr = time.Now().Add(pause), err
			if err == nil {
				s.keys = keys
			}
		}
		s.mu.Unlock()

		if current {
			break
		}
	}

	return key, ok, err
}

// forget makes changes of keys effective at once on this instance.
func (s *apiKeyStore) forget(ids ...uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.version++
	s.nextLoad = time.Time{}
	for keyID, key := range s.keys {
		if slices.Contains(ids, key.id) {
			delete(s.keys, keyID)
		}
	}
}

// loadAPIKeys reads the keys that are neither expired nor revoked.
func (as *AuthService) loadAPIKeys(
	ctx context.Context,
	predicates ...*db.Predicate,
) (map[string]apiKeyState, error) {
	now := time.Now()
	// The getter of the hash asks for this value.
	ctx = context.WithValue(ctx, "keepapikeyhash", "true") //nolint:revive,staticcheck
	stored, err := db.Builder[*fs.APIKey](as.DB()).
		Where(db.Null("revoked_at", true), db.GT("expires_at", now)).
		Where(predicates...).
		Select("id", "key_id", "key_hash", "role_ids", "created_by", "expires_at", "last_used_at").
		Get(ctx)
	if err != nil {
		return nil, err
	}

	keys := make(map[string]apiKeyState, len(stored))
	for _, key := range stored {
		if key.ExpiresAt == nil {
			continue
		}

		state := apiKeyState{
			id:        key.ID,
			hash:      key.KeyHash,
			creatorID: key.CreatedBy,
			roleIDs:   parseRoleIDs(key.RoleIDs),
			expiresAt: *key.ExpiresAt,
			checkedAt: now,
		}
		if key.LastUsedAt != nil {
			state.lastUsed = *key.LastUsedAt
		}
		keys[key.KeyID] = state
	}

	return keys, nil
}

func parseRoleIDs(values []string) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(values))
	for _, value := range values {
		if id, err := uuid.Parse(value); err == nil {
			ids = append(ids, id)
		}
	}

	return ids
}
