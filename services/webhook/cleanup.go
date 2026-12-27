package webhookservice

import (
	"context"
	"encoding/binary"
	"errors"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
)

const cleanupInterval = time.Hour

// StartCleanup removes old deliveries in the background, until the returned function is
// called.
func (ws *WebhookService) StartCleanup() (stop func()) {
	if !ws.config.IsEnabled() {
		return func() {}
	}

	lastErr := ""
	return utils.RunPeriodically(cleanupInterval, func(ctx context.Context) error {
		err := ws.cleanup(ctx, time.Now())
		if err == nil {
			lastErr = ""
		} else if ctx.Err() == nil && err.Error() != lastErr {
			lastErr = err.Error()
			ws.app.Logger().Errorf("webhook: old deliveries cannot be removed: %v", err)
		}
		return err
	})
}

func (ws *WebhookService) cleanup(ctx context.Context, now time.Time) error {
	client := ws.app.DB()
	build := sql.Dialect(client.Dialect())
	webhooks := func(where ...*sql.Predicate) *sql.Selector {
		selector := build.Select("id").From(build.Table(fs.WebhookTable))
		for _, predicate := range where {
			selector.Where(predicate)
		}
		return selector
	}

	// An instance can store a delivery shortly after another one has deleted the webhook.
	errs := []error{deleteDeliveries(ctx, client, func(t *sql.SelectTable) *sql.Predicate {
		return sql.NotIn(t.C("webhook_id"), webhooks())
	})}

	if retention := ws.config.Retention(); retention > 0 {
		cutoff := now.Add(-retention)
		errs = append(errs,
			deleteDeliveries(ctx, client, func(t *sql.SelectTable) *sql.Predicate {
				return sql.And(sql.GT(t.C("finished_at"), 0), sql.LT(t.C("finished_at"), cutoff.UnixMilli()))
			}),
			// They wait for a webhook that is turned off.
			deleteDeliveries(ctx, client, func(t *sql.SelectTable) *sql.Predicate {
				return sql.And(
					sql.EQ(t.C("status"), statusPending),
					sql.LT(t.C("id"), firstID(cutoff)),
					sql.In(t.C("webhook_id"), webhooks(sql.EQ("active", false))),
				)
			}),
		)
	}

	return errors.Join(append(errs, removePreviousSecrets(ctx, client, now))...)
}

// removePreviousSecrets forgets the secrets that are not used for signatures anymore.
func removePreviousSecrets(ctx context.Context, client db.Client, now time.Time) error {
	_, err := exec(ctx, client, sql.Dialect(client.Dialect()).Update(fs.WebhookTable).
		Set("previous_secret", "").Set("previous_until", 0).
		Where(sql.And(sql.GT("previous_until", 0), sql.LT("previous_until", now.UnixMilli()))))

	return err
}

// firstID returns an ID that is not after those of messages of this time.
func firstID(t time.Time) uuid.UUID {
	id := uuid.UUID{6: 0x70, 8: 0x80}
	var ms [8]byte
	binary.BigEndian.PutUint64(ms[:], uint64(max(t.UnixMilli(), 0)))
	copy(id[:6], ms[2:])

	return id
}
