package authservice

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/apikey"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeAPIKeys is the database of a store.
type fakeAPIKeys struct {
	mu      sync.Mutex
	keys    map[string]apiKeyState
	err     error
	all     int // how often all keys were loaded
	single  int
	loading func()
}

func (f *fakeAPIKeys) store() *apiKeyStore {
	return &apiKeyStore{load: func(_ context.Context, predicates ...*db.Predicate) (map[string]apiKeyState, error) {
		f.mu.Lock()
		result, err, loading := map[string]apiKeyState{}, f.err, f.loading
		for id, key := range f.keys {
			if len(predicates) == 0 || predicates[0].Value == id {
				key.checkedAt = time.Now()
				result[id] = key
			}
		}
		if len(predicates) == 0 {
			f.all++
		} else {
			f.single++
		}
		f.mu.Unlock()
		if loading != nil {
			loading()
		}
		if err != nil {
			return nil, err
		}
		return result, nil
	}}
}

func TestAPIKeyStore(t *testing.T) {
	ctx, id := context.Background(), uuid.New()
	found := func(s *apiKeyStore, key string, ttl time.Duration) bool {
		state, ok, err := s.find(ctx, key, ttl)
		require.NoError(t, err)
		assert.Equal(t, ok, state.id != uuid.Nil)
		return ok
	}

	t.Run("unknown keys load at most once per second", func(t *testing.T) {
		f := &fakeAPIKeys{keys: map[string]apiKeyState{"a": {id: id}}}
		s := f.store()
		var group sync.WaitGroup
		for range 200 {
			group.Go(func() { _, _, _ = s.find(ctx, uuid.NewString(), time.Minute) })
		}
		group.Wait()
		assert.Equal(t, 1, f.all)
		assert.True(t, found(s, "a", time.Minute))
		assert.Equal(t, 1, f.all)
		assert.Zero(t, f.single)
		assert.Len(t, s.keys, 1, "unknown keys are not stored")

		// Another instance creates a key.
		f.keys["b"] = apiKeyState{id: uuid.New()}
		assert.False(t, found(s, "b", time.Minute))
		s.nextLoad = time.Now()
		assert.True(t, found(s, "b", time.Minute))
	})

	t.Run("known keys are checked again after the ttl", func(t *testing.T) {
		f := &fakeAPIKeys{keys: map[string]apiKeyState{"a": {id: id}}}
		s := f.store()
		assert.True(t, found(s, "a", time.Minute))
		delete(f.keys, "a") // revoked by another instance
		assert.True(t, found(s, "a", time.Minute))
		assert.False(t, found(s, "a", 0))
		assert.False(t, found(s, "a", time.Minute))
		assert.Equal(t, 1, f.all)
		assert.Equal(t, 1, f.single)
	})

	t.Run("a change on this instance counts at once", func(t *testing.T) {
		f := &fakeAPIKeys{keys: map[string]apiKeyState{"a": {id: id}}}
		s := f.store()
		assert.True(t, found(s, "a", time.Minute))
		delete(f.keys, "a")
		s.forget(id)
		assert.False(t, found(s, "a", time.Minute))
		f.keys["b"] = apiKeyState{id: uuid.New()}
		s.forget(f.keys["b"].id)
		assert.True(t, found(s, "b", time.Minute))
	})

	t.Run("a key that is revoked while it is loaded is not stored", func(t *testing.T) {
		f := &fakeAPIKeys{keys: map[string]apiKeyState{"a": {id: id}}}
		s := f.store()
		f.loading = func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.loading = nil
			delete(f.keys, "a")
			s.forget(id)
		}
		assert.False(t, found(s, "a", time.Minute))
		assert.Equal(t, 2, f.all)

		f.keys["a"] = apiKeyState{id: id}
		s.forget(id)
		assert.True(t, found(s, "a", time.Minute))
		f.loading = func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.loading = nil
			delete(f.keys, "a")
			s.forget(id)
		}
		_, _, err := s.find(ctx, "a", 0) // this request began before the revocation
		require.NoError(t, err)
		assert.False(t, found(s, "a", time.Minute))
	})

	t.Run("an error is not an unknown key", func(t *testing.T) {
		f := &fakeAPIKeys{err: errors.New("no database")}
		s := f.store()
		for range 3 {
			_, _, err := s.find(ctx, "a", time.Minute)
			assert.ErrorContains(t, err, "no database")
		}
		assert.Equal(t, 1, f.all, "the database is not asked for every request")
	})
}

// Nobody tells the server that a key expires, so the time counts, not what is stored.
func TestAPIKeyExpiresInMemory(t *testing.T) {
	service, _ := newSecurityTestService(t, nil)
	service.apiKeyLog = &logLimit{}
	_, key := apikey.New()
	f := &fakeAPIKeys{keys: map[string]apiKeyState{
		key.ID: {id: uuid.New(), hash: key.Hash, expiresAt: time.Now().Add(time.Hour)},
	}}
	service.apiKeys = f.store()
	check := func() error {
		_, _, err := service.checkAPIKey(newSecurityTestContext(), key)
		return err
	}
	require.NoError(t, check())

	state := service.apiKeys.keys[key.ID]
	state.expiresAt, state.checkedAt = time.Now(), time.Now().Add(time.Hour)
	service.apiKeys.keys[key.ID] = state
	assert.Equal(t, invalidAPIKey(), check())
	assert.Equal(t, 1, f.all)
	assert.Zero(t, f.single, "the key was not read again")
}

func TestAPIKeyUses(t *testing.T) {
	log := logger.CreateMockLogger(true)
	key := apiKeyState{id: uuid.New()}

	t.Run("one write in five minutes, and stop waits for it", func(t *testing.T) {
		var saved atomic.Int32
		uses := &apiKeyUses{save: func(_ context.Context, use apiKeyUse) error {
			time.Sleep(50 * time.Millisecond)
			assert.Equal(t, key.id, use.id)
			assert.Equal(t, "10.0.0.1", use.ip)
			saved.Add(1)
			return nil
		}}
		start := time.Now()
		for range 100 {
			uses.record(key, "10.0.0.1", log)
		}
		assert.Less(t, time.Since(start), 50*time.Millisecond, "requests do not wait")
		uses.stop()
		assert.EqualValues(t, 1, saved.Load())
		uses.forget(key.id)
		uses.record(key, "10.0.0.1", log)
		uses.stop()
		assert.EqualValues(t, 1, saved.Load(), "nothing is written after the end")
	})

	t.Run("used shortly before on another instance", func(t *testing.T) {
		uses := &apiKeyUses{save: func(context.Context, apiKeyUse) error { return errors.New("not expected") }}
		uses.record(apiKeyState{id: uuid.New(), lastUsed: time.Now().Add(-time.Minute)}, "", log)
		assert.Empty(t, uses.recorded)
	})

	t.Run("errors and panics do not end the app", func(t *testing.T) {
		calls := 0
		uses := &apiKeyUses{save: func(context.Context, apiKeyUse) error {
			calls++
			if calls == 1 {
				panic("hook")
			}
			return errors.New("no database")
		}}
		uses.record(apiKeyState{id: uuid.New()}, "", log)
		uses.record(apiKeyState{id: uuid.New()}, "", log)
		uses.stop()
		assert.Equal(t, 2, calls)
	})
}

func TestLogLimit(t *testing.T) {
	limit := &logLimit{}
	written := 0
	for range 100 {
		if allowed, _ := limit.allow(); allowed {
			written++
		}
	}
	assert.Equal(t, refusedAPIKeysPerMinute, written)
	limit.since = time.Now().Add(-time.Minute)
	allowed, skipped := limit.allow()
	assert.True(t, allowed)
	assert.Equal(t, 100-refusedAPIKeysPerMinute, skipped)
}
