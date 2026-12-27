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

// SetOIDCLimits replaces the limits, which are too long for a test.
func SetOIDCLimits(op *OIDCAuthProvider, request, retry, keysDelay, keysLifetime time.Duration) {
	op.limits = oidcLimits{request: request, retry: retry, keysDelay: keysDelay, keysLifetime: keysLifetime}
	op.client = newOIDCClient(op.limits)
}

// DiscoverOIDC returns why the discovery fails, which people only see in the log.
func DiscoverOIDC(op *OIDCAuthProvider) error {
	_, err := op.discover()
	return err
}
