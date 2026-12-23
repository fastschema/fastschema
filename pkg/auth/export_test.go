package auth

import (
	"testing"
	"time"
)

// SetNow replaces the clock of the store in tests.
func (s *MemoryRateLimitStore) SetNow(now func() time.Time) { s.now = now }

// SetRequestTimeout changes the timeout of outgoing requests until the end of the test.
func SetRequestTimeout(t *testing.T, timeout time.Duration) {
	previous := requestTimeout
	requestTimeout = timeout
	t.Cleanup(func() { requestTimeout = previous })
}
