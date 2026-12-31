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
	// maxBulkWait is how long a write waits for bulk changes. Results wait that long, and
	// then for the turn: for a claim before them, and for a pause after it. All of that
	// must be shorter than leaseMargin.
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
	turn chan struct{} // has a value while somebody has the turn
	next time.Time     // when the pause ends, belongs to the one with the turn

	mu   sync.Mutex
	bulk int           // the bulk changes that are running
	idle chan struct{} // closed after the last one
}

func newPacer() *pacer { return &pacer{turn: make(chan struct{}, 1)} }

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

// waitLimit is for the writes that begin to wait now. They should have the same one, so
// that their waits do not add up.
func waitLimit() time.Time { return time.Now().Add(maxBulkWait) }

// run calls write when it is the turn of the sender. It waits for bulk changes until the
// limit, and not at all after ctx ends.
func (p *pacer) run(ctx context.Context, limit time.Time, write func()) {
	for {
		// Without the turn, because the limit of another write can be earlier.
		if idle := p.busy(); idle != nil {
			wait(ctx, idle, time.Until(limit))
		}
		p.turn <- struct{}{}
		wait(ctx, nil, time.Until(p.next))
		if p.busy() == nil || ctx.Err() != nil || !time.Now().Before(limit) {
			break
		}
		<-p.turn
	}
	defer func() { <-p.turn }()

	started := time.Now()
	write()
	p.next = time.Now().Add(min(paceFactor*time.Since(started), maxPause))
}

// busy returns a channel that is closed after the last bulk change, or nil without one.
func (p *pacer) busy() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.bulk == 0 {
		return nil
	}

	return p.idle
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
