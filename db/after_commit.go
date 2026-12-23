package db

import (
	"context"
	"sync"
)

// AfterCommit runs fn when the mutation a create, update or delete hook runs for
// is stored: at once if it is not part of a transaction, or else after the
// transaction is committed. fn does not run if the mutation is rolled back.
//
// Use it for effects outside of the database, such as sending a message.
func AfterCommit(ctx context.Context, fn func()) {
	if tx, ok := TxFromContext(ctx).(commitNotifier); ok {
		tx.CommitHooks().add(fn)
		return
	}

	fn()
}

type commitNotifier interface {
	CommitHooks() *CommitHooks
}

// CommitHooks holds the functions to run after a transaction is committed.
type CommitHooks struct {
	mu  sync.Mutex
	fns []func()
}

func (h *CommitHooks) add(fn func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fns = append(h.fns, fn)
}

func (h *CommitHooks) len() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.fns)
}

// truncate forgets the functions that were added after there were n.
func (h *CommitHooks) truncate(n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fns = h.fns[:min(n, len(h.fns))]
}

// Run runs the functions once.
func (h *CommitHooks) Run() {
	h.mu.Lock()
	fns := h.fns
	h.fns = nil
	h.mu.Unlock()

	for _, fn := range fns {
		fn()
	}
}

// Clear forgets all functions.
func (h *CommitHooks) Clear() { h.truncate(0) }
