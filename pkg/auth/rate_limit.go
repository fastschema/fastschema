package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/google/uuid"
)

const (
	// Passwords and one-time passwords.
	rateLimitLogin = "login"
	rateLimitOTP   = "otp"
	// Requests that send an email.
	rateLimitEmail = "email"
	rateLimitIP    = "ip"

	maxRateLimitEntries = 100_000
)

var rateLimitRules = map[string]fs.RateLimitRule{
	rateLimitLogin: {Burst: 5, Recover: 5 * time.Minute, Delay: time.Second, MaxDelay: time.Minute},
	rateLimitOTP:   {Burst: 5, Recover: 5 * time.Minute, Delay: time.Second, MaxDelay: time.Minute},
	rateLimitEmail: {Burst: 3, Recover: 10 * time.Minute, Delay: 30 * time.Second, MaxDelay: 10 * time.Minute},
}

// RateLimiter slows down repeated attempts. A nil RateLimiter does not limit.
type RateLimiter struct {
	config func() *fs.RateLimitConfig
	memory fs.RateLimitStore
}

// NewRateLimiter creates a rate limiter. The limits are on if the config is nil.
func NewRateLimiter(config func() *fs.RateLimitConfig) *RateLimiter {
	return &RateLimiter{config: config, memory: NewMemoryRateLimitStore()}
}

func (rl *RateLimiter) settings() (fs.RateLimitConfig, bool) {
	if rl == nil {
		return fs.RateLimitConfig{}, false
	}

	config := fs.RateLimitConfig{}
	if c := rl.config(); c != nil {
		config = *c
	}
	if config.Store == nil {
		config.Store = rl.memory
	}

	return config, !config.Disabled
}

// takeIP counts an attempt for the IP address of the client.
func (rl *RateLimiter) takeIP(c fs.Context) error {
	config, enabled := rl.settings()
	if !enabled || config.IPAttempts <= 0 {
		return nil
	}

	ip := c.IP()
	if addr, err := netip.ParseAddr(ip); err == nil && addr.Is6() {
		// One client usually has a whole /64 network.
		if prefix, err := addr.Prefix(64); err == nil {
			ip = prefix.String()
		}
	}

	return take(c, config.Store, rateLimitIP, ip, fs.RateLimitRule{
		Burst:    config.IPAttempts,
		Recover:  time.Second,
		Delay:    time.Second,
		MaxDelay: time.Minute,
	})
}

// take counts an attempt for an account.
func (rl *RateLimiter) take(c fs.Context, kind, account string) error {
	config, enabled := rl.settings()
	if !enabled {
		return nil
	}

	return take(c, config.Store, kind, account, rateLimitRules[kind])
}

// reset forgets the attempts for an account after a successful one.
func (rl *RateLimiter) reset(c fs.Context, kind, account string) {
	config, enabled := rl.settings()
	if !enabled {
		return
	}

	if err := config.Store.Reset(c, rateLimitKey(kind, account)); err != nil {
		c.Logger().Errorf("failed to reset rate limit: %v", err)
	}
}

func take(c fs.Context, store fs.RateLimitStore, kind, value string, rule fs.RateLimitRule) error {
	wait, err := store.Take(c, rateLimitKey(kind, value), rule)
	if err != nil {
		// An outage of the store must not lock everyone out.
		c.Logger().Errorf("failed to check rate limit: %v", err)
		return nil
	}

	if wait > 0 {
		c.Header("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		return ERR_TOO_MANY_ATTEMPTS
	}

	return nil
}

// rateLimitKey has a fixed length, whatever the client sends as login or email.
func rateLimitKey(kind, value string) string {
	hash := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(value))))
	return kind + ":" + hex.EncodeToString(hash[:])
}

// accountKey identifies a user by ID, because there is more than one way to
// write a login. Unknown logins are limited in the same way.
func accountKey(user *fs.User, login string) string {
	if user != nil && user.ID != uuid.Nil {
		return user.ID.String()
	}

	return login
}

type rateLimitEntry struct {
	attempts int
	since    time.Time // when the attempts were last reduced
	next     time.Time // when the next attempt is allowed
	forget   time.Time // when the entry is of no use anymore
}

// MemoryRateLimitStore is a RateLimitStore for a single instance.
type MemoryRateLimitStore struct {
	mu      sync.Mutex
	entries map[string]rateLimitEntry
	now     func() time.Time
}

func NewMemoryRateLimitStore() *MemoryRateLimitStore {
	return &MemoryRateLimitStore{entries: make(map[string]rateLimitEntry), now: time.Now}
}

func (s *MemoryRateLimitStore) Take(_ context.Context, key string, rule fs.RateLimitRule) (time.Duration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	entry, ok := s.entries[key]
	if !ok {
		s.makeRoom(now)
		entry.since = now
	}

	if now.Before(entry.next) {
		return entry.next.Sub(now), nil
	}

	if rule.Recover > 0 {
		recovered := int(now.Sub(entry.since) / rule.Recover)
		if recovered >= entry.attempts {
			entry.attempts, entry.since = 0, now
		} else {
			entry.attempts -= recovered
			entry.since = entry.since.Add(time.Duration(recovered) * rule.Recover)
		}
	}

	entry.attempts++
	if excess := entry.attempts - rule.Burst; excess >= 0 {
		delay := rule.MaxDelay
		if excess < 32 && rule.Delay<<excess < rule.MaxDelay {
			delay = rule.Delay << excess
		}
		entry.next = now.Add(delay)
	}
	entry.forget = entry.since.Add(time.Duration(entry.attempts) * rule.Recover)
	if entry.forget.Before(entry.next) {
		entry.forget = entry.next
	}
	s.entries[key] = entry

	return 0, nil
}

func (s *MemoryRateLimitStore) Reset(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, key)
	return nil
}

// makeRoom keeps the memory bounded when someone sends many different logins.
// Entries that have to wait are kept as long as possible.
func (s *MemoryRateLimitStore) makeRoom(now time.Time) {
	if len(s.entries) < maxRateLimitEntries {
		return
	}

	for key, entry := range s.entries {
		if now.After(entry.forget) {
			delete(s.entries, key)
		}
	}

	const target = maxRateLimitEntries * 3 / 4
	for _, keepWaiting := range []bool{true, false} {
		for key, entry := range s.entries {
			if len(s.entries) <= target {
				return
			}
			if keepWaiting && !entry.next.IsZero() {
				continue
			}
			delete(s.entries, key)
		}
	}
}
