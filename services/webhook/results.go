package webhookservice

import (
	"context"
	"slices"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
)

const (
	// resultDelay is how long a result waits for others at most.
	resultDelay = 100 * time.Millisecond
	maxResults  = 100
)

// result is a change of a delivery that this instance has claimed.
type result struct {
	delivery *fs.WebhookDelivery
	set      func(update *sql.UpdateBuilder)
}

// resultWriter stores results together. SQLite has one writer at a time, and each
// transaction waits for the disk: with one per message, a fast receiver would keep the
// other writers waiting.
type resultWriter struct {
	service  *WebhookService
	results  chan result
	finished chan struct{}
}

func newResultWriter(service *WebhookService) *resultWriter {
	w := &resultWriter{service: service, results: make(chan result, maxResults), finished: make(chan struct{})}
	go w.run()
	return w
}

func (w *resultWriter) run() {
	defer close(w.finished)
	for first := range w.results {
		w.service.storeResults(w.collect(first)...)
	}
}

func (w *resultWriter) collect(first result) []result {
	results, timeout := []result{first}, time.After(resultDelay)
	for len(results) < maxResults {
		select {
		case next, open := <-w.results:
			if !open {
				return results
			}
			results = append(results, next)
		case <-timeout:
			return results
		}
	}

	return results
}

func (w *resultWriter) add(r result) { w.results <- r }

// close stores the results that are left. There must be no other ones after that.
func (w *resultWriter) close() {
	close(w.results)
	<-w.finished
}

func (ws *WebhookService) storeResults(results ...result) {
	// In the same order as other instances, so that they cannot block each other.
	slices.SortFunc(results, func(a, b result) int { return compareIDs(a.delivery.ID, b.delivery.ID) })
	ws.store(results[0].delivery, func(ctx context.Context) error {
		if len(results) == 1 {
			return updateClaimed(ctx, ws.app.DB(), results[0].delivery, results[0].set)
		}

		return db.WithTx(ws.app.DB(), ctx, func(tx db.Client) error {
			for _, r := range results {
				if err := updateClaimed(ctx, tx, r.delivery, r.set); err != nil {
					return err
				}
			}
			return nil
		})
	})
}
