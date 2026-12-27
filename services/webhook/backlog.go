package webhookservice

import (
	"context"
	"errors"
	"fmt"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
)

const (
	// defaultMaxPending is how many messages can wait for a webhook.
	defaultMaxPending = 100_000
	backlogInterval   = time.Minute
)

// turnOffBacklogs turns the webhooks off that have too many waiting messages, because
// the database would grow without a limit. Messages from before the webhook was turned
// on do not count, so that somebody can turn it on again to have them sent.
func (ws *WebhookService) turnOffBacklogs(ctx context.Context) error {
	client := ws.app.DB()
	webhooks, err := db.Builder[*fs.Webhook](client).
		Where(db.IsTrue("active")).
		Select("id", "name", "activated_at").
		Get(ctx)
	if err != nil {
		return err
	}

	var errs []error
	for _, webhook := range webhooks {
		build := sql.Dialect(client.Dialect())
		// Only reads the index, and not more of it than the limit.
		query, args := build.Select("id").From(build.Table(fs.WebhookDeliveryTable)).
			Where(sql.And(
				sql.EQ("webhook_id", webhook.ID),
				sql.EQ("status", statusPending),
				sql.GTE("id", firstID(time.UnixMilli(webhook.ActivatedAt))),
			)).
			Limit(1).Offset(ws.maxPending).Query()
		rows, err := client.Query(ctx, query, args...)
		if err == nil && len(rows) > 0 {
			err = ws.turnOff(ctx, webhook, fmt.Sprintf(
				"More than %d messages were waiting, because there are more changes than the receiver accepts", ws.maxPending,
			))
		}
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}
