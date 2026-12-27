package webhookservice

import (
	"context"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
)

const (
	maxBatch = 100
	// A batch that takes less time than fastBatch is followed by a larger one.
	fastBatch = time.Second
	// maxBatchTime is when the rest of a batch is given back. Other webhooks may wait
	// for the request, and the lease must not end.
	maxBatchTime = 5 * time.Second
)

// batchSize returns how many deliveries a webhook gets for one request after the other.
func (s *sender) batchSize(webhook *fs.Webhook) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	if webhook.Failures > 0 {
		return 1
	}

	return max(s.sizes[webhook.ID], 1)
}

func (s *sender) setBatchSize(webhook uuid.UUID, size int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if size <= 1 {
		delete(s.sizes, webhook)
	} else {
		s.sizes[webhook] = min(size, maxBatch)
	}
}

// send sends the deliveries one after the other. It gives the rest back after a failure,
// if it takes too long, and if the app stops or the webhook is changed.
func (s *sender) send(webhook *fs.Webhook, deliveries []*fs.WebhookDelivery, changes int64) {
	defer s.end(webhook.ID)

	started, sent := time.Now(), 0
	for i, delivery := range deliveries {
		if i > 0 && (s.ctx.Err() != nil || time.Since(started) > maxBatchTime || s.service.changes.Load() != changes) {
			break
		}

		sent++
		if !s.sendOne(webhook, delivery) {
			s.setBatchSize(webhook.ID, 1)
			s.release(deliveries[sent:])
			return
		}
	}

	if sent == len(deliveries) && time.Since(started) < fastBatch {
		s.setBatchSize(webhook.ID, 2*sent)
	} else {
		s.setBatchSize(webhook.ID, sent/2)
	}
	s.release(deliveries[sent:])
}

// sendOne returns false if the receiver has not accepted the message. The payload is
// loaded only now, because a batch of large ones would need much memory.
func (s *sender) sendOne(webhook *fs.Webhook, delivery *fs.WebhookDelivery) bool {
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()
	stored, err := db.Builder[*fs.WebhookDelivery](s.service.app.DB()).
		Where(db.EQ("id", delivery.ID), db.EQ("lease", delivery.Lease)).
		Get(ctx)
	if err != nil {
		s.service.app.Logger().Errorf("webhook: delivery %s cannot be loaded: %v", delivery.ID, err)
		s.release([]*fs.WebhookDelivery{delivery})
		return false
	}
	if len(stored) == 0 {
		return true // it was deleted with its webhook
	}

	return s.service.deliver(s.abortCtx, webhook, stored[0], s.results.add)
}

// release gives deliveries back that were claimed, but not sent.
func (s *sender) release(deliveries []*fs.WebhookDelivery) {
	if len(deliveries) == 0 {
		return
	}

	ids := utils.Map(deliveries, func(d *fs.WebhookDelivery) any { return d.ID })
	s.service.pace.run(s.ctx, func() {
		s.service.store(deliveries[0], func(ctx context.Context) error {
			client := s.service.app.DB()
			update := sql.Dialect(client.Dialect()).Update(fs.WebhookDeliveryTable)
			giveBack(update)
			_, err := exec(ctx, client, update.Set("lease", "").
				Where(sql.And(sql.In("id", ids...), sql.EQ("lease", deliveries[0].Lease))))
			return err
		})
	})
}

// giveBack undoes the attempt of a claim.
func giveBack(update *sql.UpdateBuilder) {
	update.Add("attempts", -1).Set("next_attempt_at", time.Now().UnixMilli())
}
