package schemastore

import (
	"context"
	"strings"
	"sync"
	"time"
)

// begin starts to renew the lease of a change.
func (s *Database) begin(c *change) {
	ctx, cancel := context.WithCancel(context.Background())
	c.state, c.stop = StatePending, sync.OnceFunc(cancel)
	s.change = c

	table := s.table
	go func() {
		ticker := time.NewTicker(leaseInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.attend(ctx, table, c)
			}
		}
	}()
}

// attend renews the lease of a change, or stores its result if that was not possible.
func (s *Database) attend(ctx context.Context, table *table, c *change) {
	// The lock is not held for the statement, because it can wait for the migration.
	if now, err := table.now(ctx); err == nil {
		_, _ = table.change(ctx, c.version, s.owner, map[string]any{"lease_until": now + leaseTime.Milliseconds()})
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.change == c && c.state != StatePending && ctx.Err() == nil {
		s.tryFinish(ctx)
	}
}

// finish ends the change of this process.
func (s *Database) finish(ctx context.Context, state string, cause error) {
	if s.change == nil || s.change.state != StatePending {
		return
	}
	s.change.state = state
	if cause != nil {
		s.change.err = storedError(cause)
	}
	if !s.tryFinish(ctx) {
		s.options.Logger.Errorf("schemas: the database does not store that version %d is %s, it is tried again",
			s.change.version, state)
	}
}

// tryFinish stores the result of the change. It returns false if that must be tried again.
func (s *Database) tryFinish(ctx context.Context) bool {
	c := s.change
	now, err := s.table.now(ctx)
	if err != nil {
		return false
	}
	values := map[string]any{"state": c.state, "error": c.err, "lease_until": 0}
	if c.state == StateApplied {
		values["applied_at"] = now
	}
	changed, err := s.table.change(ctx, c.version, s.owner, values)
	if err != nil {
		return false
	}
	if !changed {
		// The answer to an earlier try can be lost.
		stored, err := s.table.get(ctx, c.version)
		if err != nil {
			return false
		}
		if stored == nil || stored.Owner != s.owner || stored.State != c.state {
			s.options.Logger.Errorf("schemas: version %d is %s, but another process has changed it. Restart the app",
				c.version, c.state)
		}
	}
	c.stop()
	s.change = nil

	return true
}

const maxErrorSize = 4096

// storedError returns what all databases can store of an error.
func storedError(err error) string {
	text := strings.ReplaceAll(err.Error(), "\x00", "")
	return strings.ToValidUTF8(text[:min(len(text), maxErrorSize)], "")
}
