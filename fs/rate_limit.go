package fs

import (
	"context"
	"time"
)

// RateLimitConfig configures how attempts to log in, to recover an account and
// to verify a one-time password are slowed down.
//
// The limits per account are on by default. After a few attempts each further
// one has to wait, up to a minute (ten minutes for requests that send an email).
// Accounts are never locked.
type RateLimitConfig struct {
	Disabled bool `json:"disabled"` // default: false

	// IPAttempts is how many attempts an IP address has before it is slowed down
	// to about one per second. By default it is 50 if Config.TrustedProxies is
	// set and off otherwise, because behind an undeclared proxy all clients have
	// the same address. A negative value turns it off.
	IPAttempts int `json:"ip_attempts"`

	// Store keeps the attempts. The default store is in memory, so each instance
	// counts on its own and forgets the attempts on restart.
	Store RateLimitStore `json:"-"`
}

// Clone creates a copy of RateLimitConfig. The store is shared.
func (rc *RateLimitConfig) Clone() *RateLimitConfig {
	if rc == nil {
		return nil
	}
	clone := *rc
	return &clone
}

// RateLimitRule describes how attempts are slowed down.
type RateLimitRule struct {
	Burst    int           // Attempts that do not have to wait
	Recover  time.Duration // Time after which one attempt is forgotten
	Delay    time.Duration // Wait after the burst, doubled with each further attempt
	MaxDelay time.Duration
}

// RateLimitStore keeps the attempts of the rate limits. Implement it to share
// the attempts between several instances. It must be safe for concurrent use.
type RateLimitStore interface {
	// Take counts an attempt. If the key has to wait, it returns the remaining
	// time and does not count the attempt. Both must be one atomic operation.
	Take(ctx context.Context, key string, rule RateLimitRule) (wait time.Duration, err error)

	// Reset forgets the attempts of a key.
	Reset(ctx context.Context, key string) error
}
