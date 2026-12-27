package webhookservice

import (
	"context"
	"sync"
	"time"

	"github.com/fastschema/fastschema/db"
)

const (
	// bulkRecords is how many records a change needs so that the sender waits for it.
	bulkRecords = 100
	// maxBulkWait must be shorter than leaseMargin.
	maxBulkWait = 30 * time.Second

	// After a write, the sender leaves the database to others for paceFactor times as
	// long.
	paceFactor = 4
	maxPause   = 2 * time.Second
)

// pacer lets the sender write only once at a time, and gives way to the other writers.
// SQLite has one writer at a time. A bulk change can become several times slower if more
// than one other writer waits for it, until they fail with "database is locked".
type pacer struct {
	turn sync.Mutex
	next time.Time // of a write

	mu   sync.Mutex
	bulk int           // the bulk changes that are running
	idle chan struct{} // closed after the last one
}

// begin is called before a bulk change, and the returned function after it.
func (p *pacer) begin() (end func()) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.bulk == 0 {
		p.idle = make(chan struct{})
	}
	p.bulk++

	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()

		p.bulk--
		if p.bulk == 0 {
			close(p.idle)
		}
	}
}

// run calls write when it is the turn of the sender. It does not wait after ctx ends.
func (p *pacer) run(ctx context.Context, write func()) {
	p.turn.Lock()
	defer p.turn.Unlock()

	wait(ctx, nil, time.Until(p.next))
	p.mu.Lock()
	bulk, idle := p.bulk > 0, p.idle
	p.mu.Unlock()
	if bulk {
		wait(ctx, idle, maxBulkWait)
	}

	started := time.Now()
	write()
	p.next = time.Now().Add(min(paceFactor*time.Since(started), maxPause))
}

// wait returns after the time, or if one of the others ends before.
func wait(ctx context.Context, done <-chan struct{}, limit time.Duration) {
	timer := time.NewTimer(limit)
	defer timer.Stop()

	select {
	case <-timer.C:
	case <-done:
	case <-ctx.Done():
	}
}

// Begin implements db.MutationObserver.
func (ws *WebhookService) Begin(mutation *db.RecordedMutation) (end func()) {
	if len(mutation.Originals) < bulkRecords {
		return func() {}
	}

	return ws.pace.begin()
}
