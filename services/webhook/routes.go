package webhookservice

import (
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/google/uuid"
)

// CreateResource adds the routes to manage webhooks. Every handler checks that a root
// user sends the request, because permissions could be given to other roles.
func (ws *WebhookService) CreateResource(api *fs.Resource) {
	id := func(description string) fs.Args {
		return fs.Args{"id": fs.CreateArg(fs.TypeUUID, description)}
	}
	webhook, delivery := id("The ID of the webhook"), id("The ID of the delivery")

	api.Group("webhook").
		Add(fs.NewResource("list", ws.List, &fs.Meta{Get: "/"})).
		Add(fs.NewResource("create", ws.Create, &fs.Meta{Post: "/"})).
		Add(fs.NewResource("deliveries", ws.Deliveries, &fs.Meta{
			Get: "/delivery",
			Args: fs.Args{
				"webhook": {Type: fs.TypeUUID, Description: "Only deliveries of this webhook"},
				"status":  {Type: fs.TypeString, Description: "Only pending, success or failed deliveries"},
				"page":    {Type: fs.TypeUint, Description: "The page number"},
				"limit":   {Type: fs.TypeUint, Description: "The number of deliveries per page, at most 100"},
			},
		})).
		Add(fs.NewResource("delivery", ws.Delivery, &fs.Meta{Get: "/delivery/:id", Args: delivery})).
		Add(fs.NewResource("resend", ws.Resend, &fs.Meta{Post: "/delivery/:id/resend", Args: delivery})).
		Add(fs.NewResource("update", ws.Update, &fs.Meta{Put: "/:id", Args: webhook})).
		Add(fs.NewResource("delete", ws.Delete, &fs.Meta{Delete: "/:id", Args: webhook})).
		Add(fs.NewResource("rotate", ws.Rotate, &fs.Meta{Post: "/:id/rotate", Args: webhook})).
		Add(fs.NewResource("test", ws.Test, &fs.Meta{Post: "/:id/test", Args: webhook}))
}

func (ws *WebhookService) checkAccess(c fs.Context) error {
	user := c.User()
	if user == nil {
		return errors.Unauthorized("Only root users can manage webhooks")
	}
	if !user.IsRoot() {
		return errors.Forbidden("Only root users can manage webhooks")
	}
	if !ws.config.IsEnabled() {
		return errors.Forbidden("Webhooks are turned off. Set WEBHOOK_ENABLED=true to use them")
	}

	return nil
}

// WebhookInfo describes a webhook.
type WebhookInfo struct {
	ID             uuid.UUID  `json:"id"`
	Name           string     `json:"name"`
	URL            string     `json:"url"`
	Schemas        []string   `json:"schemas"` // "*" for all
	Events         []string   `json:"events"`  // content.create, content.update and content.delete
	Active         bool       `json:"active"`
	DisabledReason string     `json:"disabled_reason"` // why it was turned off automatically
	Failures       int64      `json:"failures"`        // failed attempts since the last success
	FailingSince   *time.Time `json:"failing_since"`
	CreatedBy      *uuid.UUID `json:"created_by"`
	CreatedAt      *time.Time `json:"created_at"`
	UpdatedAt      *time.Time `json:"updated_at"`
	// PreviousSecretUntil is how long messages are also signed with the previous secret.
	PreviousSecretUntil *time.Time `json:"previous_secret_until"`

	// Secret verifies the messages. Only the answers of a create and a rotation have it.
	Secret string `json:"secret,omitempty"`
}

// WebhookList has all webhooks, the newest first.
type WebhookList struct {
	Items []*WebhookInfo `json:"items"`
}

// WebhookInput is the request to create or update a webhook. An update keeps the fields
// that are missing.
type WebhookInput struct {
	Name    *string   `json:"name"`
	URL     *string   `json:"url"`
	Schemas *[]string `json:"schemas"`
	Events  *[]string `json:"events"`
	Active  *bool     `json:"active"` // default: true
}

// DeliveryInfo describes a message for a webhook and the answer to the last attempt.
type DeliveryInfo struct {
	ID             uuid.UUID  `json:"id"`
	WebhookID      uuid.UUID  `json:"webhook_id"`
	Event          string     `json:"event"`
	Schema         string     `json:"schema"`
	RecordID       string     `json:"record_id"`
	Status         string     `json:"status"` // pending, success or failed
	Attempts       int64      `json:"attempts"`
	CreatedAt      time.Time  `json:"created_at"`
	NextAttemptAt  *time.Time `json:"next_attempt_at"` // of a pending delivery
	LastAttemptAt  *time.Time `json:"last_attempt_at"`
	FinishedAt     *time.Time `json:"finished_at"`
	ResponseStatus int64      `json:"response_status"` // 0 without an answer
	DurationMS     int64      `json:"duration_ms"`
	Error          string     `json:"error"`

	// Only the answer for a single delivery has the texts of the request and the answer.
	Payload      string `json:"payload,omitempty"`
	ResponseBody string `json:"response_body,omitempty"`
}

// DeliveryList is a page of deliveries, the newest first.
type DeliveryList struct {
	Total       int             `json:"total"`
	PerPage     int             `json:"per_page"`
	CurrentPage int             `json:"current_page"`
	LastPage    int             `json:"last_page"`
	Items       []*DeliveryInfo `json:"items"`
}

func describeWebhook(webhook *fs.Webhook) *WebhookInfo {
	return &WebhookInfo{
		ID: webhook.ID, Name: webhook.Name, URL: webhook.URL,
		Schemas: append([]string{}, webhook.Schemas...), Events: append([]string{}, webhook.Events...),
		Active: webhook.Active, DisabledReason: webhook.DisabledReason,
		Failures: webhook.Failures, FailingSince: optionalTime(webhook.FailingSince),
		CreatedBy: webhook.CreatedBy, CreatedAt: webhook.CreatedAt, UpdatedAt: webhook.UpdatedAt,
		PreviousSecretUntil: optionalTime(webhook.PreviousUntil),
	}
}

func describeDelivery(d *fs.WebhookDelivery) *DeliveryInfo {
	info := &DeliveryInfo{
		ID: d.ID, WebhookID: d.WebhookID, Event: d.Event, Schema: d.SchemaName, RecordID: d.RecordID,
		Status: d.Status, Attempts: d.Attempts, CreatedAt: idTime(d.ID),
		LastAttemptAt: optionalTime(d.LastAttemptAt), FinishedAt: optionalTime(d.FinishedAt),
		ResponseStatus: d.ResponseStatus, DurationMS: d.DurationMS, Error: d.Error,
		Payload: d.Payload, ResponseBody: d.ResponseBody,
	}
	if d.Status == statusPending {
		info.NextAttemptAt = optionalTime(d.NextAttemptAt)
	}

	return info
}

// optionalTime converts milliseconds since 1970.
func optionalTime(ms int64) *time.Time {
	if ms == 0 {
		return nil
	}

	t := time.UnixMilli(ms).UTC()
	return &t
}
