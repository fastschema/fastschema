package auth

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMemoryRateLimitStore(t *testing.T) {
	ctx := context.Background()
	rule := fs.RateLimitRule{Burst: 3, Recover: time.Minute, Delay: time.Second, MaxDelay: 5 * time.Second}
	create := func() (*MemoryRateLimitStore, func(time.Duration), func(string) time.Duration) {
		now := time.Unix(1_000_000, 0)
		store := NewMemoryRateLimitStore()
		store.now = func() time.Time { return now }
		take := func(key string) time.Duration {
			wait, err := store.Take(ctx, key, rule)
			require.NoError(t, err)
			return wait
		}
		return store, func(d time.Duration) { now = now.Add(d) }, take
	}

	t.Run("delays double up to the maximum", func(t *testing.T) {
		_, sleep, take := create()
		assert.Zero(t, take("a"))
		assert.Zero(t, take("a"))
		for _, delay := range []time.Duration{1, 2, 4, 5, 5} {
			assert.Zero(t, take("a"))
			assert.Equal(t, delay*time.Second, take("a"))
			sleep(delay*time.Second - time.Millisecond)
			assert.Equal(t, time.Millisecond, take("a"), "waiting must not add attempts")
			sleep(time.Millisecond)
		}
		assert.Zero(t, take("b"), "keys are independent")
	})

	t.Run("attempts are forgotten", func(t *testing.T) {
		_, sleep, take := create()
		for range 3 {
			assert.Zero(t, take("a"))
		}
		assert.Equal(t, time.Second, take("a"))
		sleep(time.Minute)
		assert.Zero(t, take("a"))
		assert.Equal(t, time.Second, take("a"), "one attempt per minute is forgotten")
		sleep(time.Hour)
		assert.Zero(t, take("a"))
		assert.Zero(t, take("a"))
		assert.Zero(t, take("a"))
		assert.Equal(t, time.Second, take("a"))
	})

	t.Run("reset", func(t *testing.T) {
		store, _, take := create()
		for range 3 {
			assert.Zero(t, take("a"))
		}
		assert.NotZero(t, take("a"))
		require.NoError(t, store.Reset(ctx, "a"))
		assert.Zero(t, take("a"))
	})

	t.Run("no delay overflows", func(t *testing.T) {
		_, sleep, take := create()
		for range 100 {
			assert.Zero(t, take("a"))
			sleep(5 * time.Second)
		}
		assert.Zero(t, take("a"))
		assert.Equal(t, 5*time.Second, take("a"))
	})

	t.Run("memory is bounded", func(t *testing.T) {
		store, _, take := create()
		for range 3 {
			assert.Zero(t, take("waiting"))
		}
		for i := range maxRateLimitEntries + 10 {
			take(strconv.Itoa(i))
		}
		assert.LessOrEqual(t, len(store.entries), maxRateLimitEntries)
		assert.NotZero(t, take("waiting"), "other keys must not free a key that has to wait")
	})

	t.Run("concurrent attempts", func(t *testing.T) {
		_, _, take := create()
		var allowed atomic.Int32
		var wg sync.WaitGroup
		for range 50 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if take("a") == 0 {
					allowed.Add(1)
				}
			}()
		}
		wg.Wait()
		assert.Equal(t, int32(3), allowed.Load())
	})
}
