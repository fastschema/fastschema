package fs

import (
	"time"

	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

const (
	// WebhookSchema and WebhookDeliverySchema are the names of the schemas of Webhook and
	// WebhookDelivery. They are not available in the content API, for anyone.
	WebhookSchema         = "_webhook"
	WebhookTable          = "_webhooks"
	WebhookDeliverySchema = "_webhook_delivery"
	WebhookDeliveryTable  = "_webhook_deliveries"

	// WebhookSecretKey is the key in the context of a query that needs the secrets.
	WebhookSecretKey = "keepwebhooksecret"
)

// Webhook is a URL that gets a request when content is created, updated or deleted.
// Queries return no secrets, so that they do not leave the server by mistake, unless the
// context has the value "true" for the key WebhookSecretKey.
type Webhook struct {
	_       any       `json:"-" fs:"name=_webhook;namespace=_webhooks;label_field=name"`
	ID      uuid.UUID `json:"id" fs:"type=uuid"`
	Name    string    `json:"name" fs:"size=255"`
	URL     string    `json:"url" fs:"type=text"`
	Schemas []string  `json:"schemas" fs:"type=json"` // "*" for all
	Events  []string  `json:"events" fs:"type=json"`
	Active  bool      `json:"active"`

	// The secrets are encrypted with the key of the app. The previous one is still used
	// until PreviousUntil, in milliseconds since 1970.
	Secret         string `json:"secret,omitempty" fs:"type=text" fs.getter:"$context.Value('keepwebhooksecret') == 'true' ? $args.Value : $undefined"`
	PreviousSecret string `json:"previous_secret,omitempty" fs:"type=text;optional" fs.getter:"$context.Value('keepwebhooksecret') == 'true' ? $args.Value : $undefined"`
	PreviousUntil  int64  `json:"previous_until" fs:"default=0"`

	CreatedBy *uuid.UUID `json:"created_by,omitempty" fs:"type=uuid;optional"`

	// Failures counts the failed attempts since the last successful one, FailingSince is
	// when the first of them was, in milliseconds since 1970.
	Failures       int64  `json:"failures" fs:"default=0"`
	FailingSince   int64  `json:"failing_since" fs:"default=0"`
	DisabledReason string `json:"disabled_reason,omitempty" fs:"type=text;optional"`

	// ActivatedAt is when it was turned on the last time, in milliseconds since 1970.
	ActivatedAt int64 `json:"activated_at" fs:"default=0"`

	CreatedAt *time.Time `json:"created_at,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
}

func (w Webhook) Schema() *schema.Schema {
	return &schema.Schema{Fields: []*schema.Field{}}
}

// WebhookDelivery is a message for a webhook. It is stored in the transaction of the
// change and sent after that. The times are in milliseconds since 1970, because the
// databases compare the times of columns in different ways.
type WebhookDelivery struct {
	_             any       `json:"-" fs:"name=_webhook_delivery;namespace=_webhook_deliveries;label_field=event;disable_timestamp"`
	ID            uuid.UUID `json:"id" fs:"type=uuid"` // has the time of the creation
	WebhookID     uuid.UUID `json:"webhook_id" fs:"type=uuid"`
	Event         string    `json:"event" fs:"size=50"`
	SchemaName    string    `json:"schema_name" fs:"size=255"`
	RecordID      string    `json:"record_id" fs:"size=255"`
	Payload       string    `json:"payload" fs:"type=text"`
	Status        string    `json:"status" fs:"size=20"`
	Attempts      int64     `json:"attempts"`
	NextAttemptAt int64     `json:"next_attempt_at" fs:"sortable"`
	Lease         string    `json:"lease" fs:"size=36"` // of the instance that sends it
	LastAttemptAt int64     `json:"last_attempt_at"`
	FinishedAt    int64     `json:"finished_at"` // 0 while it is pending

	// The answer to the last attempt.
	ResponseStatus int64  `json:"response_status"`
	DurationMS     int64  `json:"duration_ms"`
	Error          string `json:"error" fs:"type=text"`
	ResponseBody   string `json:"response_body" fs:"type=text"`
}

func (d WebhookDelivery) Schema() *schema.Schema {
	return &schema.Schema{
		Fields: []*schema.Field{},
		DB: &schema.SchemaDB{
			Indexes: []*schema.SchemaDBIndex{
				// The next deliveries of a webhook.
				{
					Name:    "idx_webhook_delivery_due",
					Columns: []string{"webhook_id", "status", "next_attempt_at"},
				},
				// The history, which is sorted by the ID.
				{
					Name:    "idx_webhook_delivery_history",
					Columns: []string{"webhook_id", "id"},
				},
				// The cleanup.
				{
					Name:    "idx_webhook_delivery_finished",
					Columns: []string{"finished_at"},
				},
			},
		},
	}
}
