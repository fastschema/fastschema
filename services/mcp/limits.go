package mcpservice

import "sync"

// running counts the requests of every key.
type running struct {
	mu   sync.Mutex
	keys map[string]int
}

// start returns false if the key has too many requests. Otherwise, end must be called.
func (r *running) start(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.keys[key] >= maxConcurrency {
		return false
	}
	r.keys[key]++

	return true
}

func (r *running) end(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.keys[key]--; r.keys[key] <= 0 {
		delete(r.keys, key)
	}
}
