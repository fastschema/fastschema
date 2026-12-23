package db

import (
	"context"
	"slices"
	"sync"
)

// AfterCommit runs fn when the mutation a create, update or delete hook runs for
// is stored: at once if it is not part of a transaction, or else after the
// transaction is committed. fn does not run if the mutation is rolled back.
//
// Use it for effects outside of the database, such as sending a message.
func AfterCommit(ctx context.Context, fn func()) {
	AfterCommitOnce(ctx, nil, fn)
}

// AfterCommitOnce is AfterCommit for work that is only needed once for all
// mutations of a transaction, such as loading a cache again. If there already is a
// function with the same key, fn is ignored. A nil key is never the same.
func AfterCommitOnce(ctx context.Context, key any, fn func()) {
	if tx, ok := TxFromContext(ctx).(commitNotifier); ok {
		tx.CommitHooks().add(key, fn)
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
	fns []commitHook
}

type commitHook struct {
	key any
	fn  func()
}

func (h *CommitHooks) add(key any, fn func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if key != nil && slices.ContainsFunc(h.fns, func(hook commitHook) bool { return hook.key == key }) {
		return
	}
	h.fns = append(h.fns, commitHook{key, fn})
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

	for _, hook := range fns {
		hook.fn()
	}
}

// Clear forgets all functions.
func (h *CommitHooks) Clear() { h.truncate(0) }
