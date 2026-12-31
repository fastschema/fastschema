package webhookservice

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
)

const (
	// A webhook is turned off if it only had failures for this time.
	maxFailingTime = 5 * 24 * time.Hour
	minFailures    = 10

	storeAttempts = 3
)

// attempt sends a claimed delivery and stores the result at once.
func (ws *WebhookService) attempt(ctx context.Context, webhook *fs.Webhook, delivery *fs.WebhookDelivery) {
	ws.deliver(ctx, webhook, delivery, func(r result) { ws.storeResults(r) })
}

// deliver sends a claimed delivery and calls store with the result. It returns whether
// the receiver has accepted the message.
func (ws *WebhookService) deliver(
	ctx context.Context,
	webhook *fs.Webhook,
	delivery *fs.WebhookDelivery,
	store func(result),
) bool {
	maxAttempts := int64(ws.config.Attempts())
	if delivery.Event == testEvent {
		maxAttempts = 1
	}

	// The process has ended during the last attempt.
	if delivery.Attempts > maxAttempts {
		store(result{delivery: delivery, set: func(update *sql.UpdateBuilder) {
			update.Set("status", statusFailed).Set("finished_at", time.Now().UnixMilli()).
				Set("attempts", maxAttempts).Set("error", "the result of the last attempt is not known")
		}})
		return false
	}

	a := ws.request(ctx, webhook, delivery)
	if a.err != "" && ctx.Err() != nil {
		// The app is shutting down, that is not the fault of the receiver.
		store(result{delivery: delivery, set: giveBack})
		return false
	}

	now := time.Now()
	failed := a.status == http.StatusGone || delivery.Attempts >= maxAttempts
	next := now.Add(retryDelay(delivery.Attempts, a.retryAfter)).UnixMilli()
	store(result{delivery: delivery, set: func(update *sql.UpdateBuilder) {
		update.Set("response_status", a.status).Set("duration_ms", a.duration.Milliseconds()).
			Set("error", a.err).Set("response_body", a.body)
		switch {
		case a.err == "":
			update.Set("status", statusSuccess).Set("finished_at", now.UnixMilli())
		case failed:
			update.Set("status", statusFailed).Set("finished_at", now.UnixMilli())
		default:
			update.Set("next_attempt_at", next)
		}
	}})

	if delivery.Event != testEvent {
		ws.store(delivery, func(ctx context.Context) error { return ws.countResult(ctx, webhook, a, now) })
	}

	return a.err == ""
}

// store runs a query that nobody waits for, with some retries: if a result is not
// stored, the message is sent again.
func (ws *WebhookService) store(delivery *fs.WebhookDelivery, query func(ctx context.Context) error) {
	var err error
	for i := range storeAttempts {
		if i > 0 {
			time.Sleep(time.Duration(i) * 200 * time.Millisecond)
		}

		ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
		err = query(ctx)
		cancel()
		if err == nil {
			return
		}
	}

	ws.app.Logger().Errorf("webhook: the result of delivery %s cannot be stored: %v", delivery.ID, err)
}

// countResult counts the failures in a row, and turns a webhook off that does not work
// anymore. The counters do not use the model, because they are not for the audit log.
func (ws *WebhookService) countResult(ctx context.Context, webhook *fs.Webhook, a answer, now time.Time) error {
	client := ws.app.DB()
	update := sql.Dialect(client.Dialect()).Update(fs.WebhookTable)
	if a.err == "" {
		if webhook.Failures == 0 {
			return nil
		}
		_, err := exec(ctx, client, update.Set("failures", 0).Set("failing_since", 0).Where(sql.EQ("id", webhook.ID)))
		return err
	}

	if a.status == http.StatusGone {
		return ws.turnOff(ctx, webhook, "The receiver answered with status 410, so it does not want messages anymore")
	}

	if _, err := exec(ctx, client, update.Add("failures", 1).Where(sql.EQ("id", webhook.ID))); err != nil {
		return err
	}
	if _, err := exec(ctx, client, sql.Dialect(client.Dialect()).Update(fs.WebhookTable).
		Set("failing_since", now.UnixMilli()).
		Where(sql.And(sql.EQ("id", webhook.ID), sql.EQ("failing_since", 0)))); err != nil {
		return err
	}

	current, err := db.Builder[*fs.Webhook](client).Where(db.EQ("id", webhook.ID)).Select("failures", "failing_since").Get(ctx)
	if err != nil || len(current) == 0 {
		return err
	}
	since := time.UnixMilli(current[0].FailingSince)
	if current[0].Failures < minFailures || now.Sub(since) < maxFailingTime {
		return nil
	}

	return ws.turnOff(ctx, webhook, fmt.Sprintf(
		"All %d attempts since %s have failed. The last error: %s",
		current[0].Failures, since.UTC().Format(time.DateOnly), a.err,
	))
}

// turnOff deactivates a webhook, unless that has already happened.
func (ws *WebhookService) turnOff(ctx context.Context, webhook *fs.Webhook, reason string) error {
	// The hooks of an update, such as that of the audit log, take time. In a transaction,
	// they end before the commit, and no messages are stored meanwhile for a webhook that
	// is already off.
	return db.WithTx(ws.app.DB(), ctx, func(tx db.Client) error {
		model, err := tx.Model(fs.WebhookSchema)
		if err != nil {
			return err
		}

		affected, err := model.Mutation().
			Where(db.EQ("id", webhook.ID), db.IsTrue("active")).
			Update(ctx, entity.New().Set("active", false).Set("disabled_reason", reason))
		if err != nil {
			return err
		}

		db.AfterCommit(db.ContextWithTx(ctx, tx), func() {
			ws.changed(ctx)
			if affected > 0 {
				ws.app.Logger().Warn(fmt.Sprintf("webhook: '%s' (%s) is turned off. %s", webhook.Name, webhook.ID, reason))
			}
		})
		return nil
	})
}
