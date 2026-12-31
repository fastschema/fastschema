package webhookservice

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

const (
	eventPrefix = "content."
	testEvent   = "webhook.test"
)

// contentEvents are the events that a webhook can have.
var contentEvents = []string{
	eventPrefix + string(db.MutationCreate),
	eventPrefix + string(db.MutationUpdate),
	eventPrefix + string(db.MutationDelete),
}

// schemasWithoutEvents control the access to the app. Those that begin with an
// underscore belong to the app itself.
var schemasWithoutEvents = []string{"session", "role", "permission", "migration"}

func hasEvents(s *schema.Schema) bool {
	return !s.IsJunctionSchema && !strings.HasPrefix(s.Name, "_") && !slices.Contains(schemasWithoutEvents, s.Name)
}

// Records implements db.MutationRecorder.
func (ws *WebhookService) Records(s *schema.Schema, action db.MutationAction) bool {
	return len(ws.subscribers(s.Name, eventPrefix+string(action))) > 0 && hasEvents(s)
}

// Record implements db.MutationRecorder. It stores a delivery for every record and
// webhook. If that is not possible the mutation fails, because the event would be lost.
func (ws *WebhookService) Record(ctx context.Context, tx db.Client, mutation *db.RecordedMutation) error {
	event := eventPrefix + string(mutation.Action)
	webhooks := ws.subscribers(mutation.Schema.Name, event)
	if len(webhooks) == 0 {
		return nil
	}

	writer := &deliveryWriter{ctx: ctx, tx: tx}
	now := time.Now()
	err := ws.eachRecord(ctx, tx, mutation, func(id any, data *entity.Entity, changed []string) error {
		if writer.full {
			data = nil
		}
		message, err := newMessage(event, mutation.Schema, now, id, data, changed)
		if err != nil {
			return err
		}

		for _, webhook := range webhooks {
			if err := writer.add(webhook, message); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		err = writer.flush()
	}
	if err != nil {
		return fmt.Errorf("the change is not saved, because its webhook events cannot be stored: %w", err)
	}

	db.AfterCommitOnce(ctx, ws, ws.wake)
	return nil
}

// newID returns the ID of a message. It has the time, so that IDs can be sorted.
func newID() (uuid.UUID, error) { return uuid.NewV7() }

// idTime returns the time in the ID of a message.
func idTime(id uuid.UUID) time.Time {
	sec, nsec := id.Time().UnixTime()
	return time.Unix(sec, nsec).UTC()
}
