package webhookservice

import (
	"context"
	"math"
	"slices"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
)

const (
	defaultPageSize = 20
	maxPageSize     = 100
	maxTests        = 4
)

// Deliveries returns the messages for the webhooks without their texts.
func (ws *WebhookService) Deliveries(c fs.Context, _ any) (*DeliveryList, error) {
	if err := ws.checkAccess(c); err != nil {
		return nil, err
	}

	predicates := []*db.Predicate{}
	if value := c.Arg("webhook"); value != "" {
		id, err := uuid.Parse(value)
		if err != nil {
			return nil, errors.BadRequest("Invalid ID of a webhook")
		}
		predicates = append(predicates, db.EQ("webhook_id", id))
	}
	if status := c.Arg("status"); status != "" {
		if !slices.Contains([]string{statusPending, statusSuccess, statusFailed}, status) {
			return nil, errors.BadRequest("The status must be pending, success or failed")
		}
		predicates = append(predicates, db.EQ("status", status))
	}

	total, err := db.Builder[*fs.WebhookDelivery](ws.app.DB()).Where(predicates...).Count(c)
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}

	limit := c.ArgInt("limit", defaultPageSize)
	if limit < 1 {
		limit = defaultPageSize
	}
	limit = min(limit, maxPageSize)
	list := &DeliveryList{
		Total: total, PerPage: limit, CurrentPage: max(c.ArgInt("page", 1), 1),
		LastPage: int(math.Ceil(float64(total) / float64(limit))), Items: []*DeliveryInfo{},
	}
	if list.CurrentPage > list.LastPage {
		return list, nil
	}

	deliveries, err := db.Builder[*fs.WebhookDelivery](ws.app.DB()).
		Where(predicates...).
		Select(slices.DeleteFunc(slices.Clone(deliveryColumns), func(column string) bool {
			return column == "payload" || column == "response_body"
		})...).
		Order("-id").
		Limit(uint(limit)).
		Offset(uint((list.CurrentPage - 1) * limit)).
		Get(c)
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}
	list.Items = utils.Map(deliveries, describeDelivery)

	return list, nil
}

// Delivery returns a message with its texts.
func (ws *WebhookService) Delivery(c fs.Context, _ any) (*DeliveryInfo, error) {
	if err := ws.checkAccess(c); err != nil {
		return nil, err
	}

	id, err := uuid.Parse(c.Arg("id"))
	if err != nil {
		return nil, errors.BadRequest("Invalid ID of a delivery")
	}

	return ws.delivery(c, id)
}

func (ws *WebhookService) delivery(ctx context.Context, id uuid.UUID) (*DeliveryInfo, error) {
	delivery, err := db.Builder[*fs.WebhookDelivery](ws.app.DB()).Where(db.EQ("id", id)).First(ctx)
	if db.IsNotFound(err) {
		return nil, errors.NotFound("Delivery not found")
	}
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}

	return describeDelivery(delivery), nil
}

// Resend sends a message again, with the same ID and content and new attempts.
func (ws *WebhookService) Resend(c fs.Context, _ any) (*DeliveryInfo, error) {
	delivery, err := ws.Delivery(c, nil)
	if err != nil {
		return nil, err
	}

	active, err := db.Builder[*fs.Webhook](ws.app.DB()).
		Where(db.EQ("id", delivery.WebhookID), db.IsTrue("active")).
		Count(c)
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}
	if active == 0 {
		return nil, errors.BadRequest("The webhook of this delivery is turned off")
	}

	client, now := ws.app.DB(), time.Now().UnixMilli()
	affected, err := exec(c, client, sql.Dialect(client.Dialect()).Update(fs.WebhookDeliveryTable).
		Set("status", statusPending).
		Set("attempts", 0).
		Set("next_attempt_at", now).
		Set("finished_at", 0).
		Set("lease", "").
		Where(sql.And(
			sql.EQ("id", delivery.ID),
			// Not while a request is running.
			sql.Or(sql.EQ("lease", ""), sql.LTE("next_attempt_at", now)),
		)))
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}
	if affected == 0 {
		return nil, errors.UnprocessableEntity("The delivery is being sent at the moment")
	}
	ws.wake()

	return ws.delivery(c, delivery.ID)
}

// Test sends a test event and waits for the answer. That also works if the webhook is
// turned off, and has no influence on its state.
func (ws *WebhookService) Test(c fs.Context, _ any) (*DeliveryInfo, error) {
	webhook, err := ws.webhook(c)
	if err != nil {
		return nil, err
	}

	select {
	case ws.tests <- struct{}{}:
		defer func() { <-ws.tests }()
	default:
		return nil, errors.TooManyRequests("Too many test events are being sent, try again later")
	}

	id, err := newID()
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}
	now := time.Now()
	test := &message{event: testEvent}
	if err := test.encode(messageBody{
		Type: testEvent, CreatedAt: now.UTC().Format(timeFormat), Data: map[string]any{"webhook_id": webhook.ID},
	}); err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}

	delivery := &fs.WebhookDelivery{
		ID: id, WebhookID: webhook.ID, Event: testEvent, Payload: test.payload(id), Status: statusPending,
		Attempts: 1, Lease: uuid.NewString(), LastAttemptAt: now.UnixMilli(),
		NextAttemptAt: now.Add(ws.lease()).UnixMilli(),
	}
	if err := insertDeliveries(c, ws.app.DB(), delivery); err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}
	ws.attempt(context.WithoutCancel(c), webhook, delivery)

	return ws.delivery(c, id)
}

func (ws *WebhookService) lease() time.Duration { return ws.config.RequestTimeout() + leaseMargin }
