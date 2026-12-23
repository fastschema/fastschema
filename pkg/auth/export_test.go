package auth

import "time"

// SetNow replaces the clock of the store in tests.
func (s *MemoryRateLimitStore) SetNow(now func() time.Time) { s.now = now }
