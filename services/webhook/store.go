package webhookservice

import (
	"context"
	"fmt"
	"slices"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
)

// The states of a delivery.
const (
	statusPending = "pending"
	statusSuccess = "success"
	statusFailed  = "failed"
)

const (
	maxInsertRows = 100
	maxInsertSize = 1 << 20 // bytes of payloads in a statement
)

var deliveryColumns = []string{
	"id", "webhook_id", "event", "schema_name", "record_id", "payload", "status", "attempts", "next_attempt_at", "lease",
	"last_attempt_at", "finished_at", "response_status", "duration_ms", "error", "response_body",
}

// The queries of the deliveries do not use the models, because hooks and the audit log
// must not see them, and because a model cannot insert several records at once.

func exec(ctx context.Context, client db.Client, builder sql.Querier) (int, error) {
	query, args := builder.Query()
	result, err := client.Exec(ctx, query, args...)
	if err != nil {
		return 0, err
	}

	affected, err := result.RowsAffected()
	return int(affected), err
}

func insertDeliveries(ctx context.Context, client db.Client, deliveries ...*fs.WebhookDelivery) error {
	insert := sql.Dialect(client.Dialect()).Insert(fs.WebhookDeliveryTable).Columns(deliveryColumns...)
	for _, d := range deliveries {
		insert.Values(
			d.ID, d.WebhookID, d.Event, d.SchemaName, utils.If(len(d.RecordID) > 255, "", d.RecordID), d.Payload,
			d.Status, d.Attempts, d.NextAttemptAt, d.Lease,
			d.LastAttemptAt, d.FinishedAt, d.ResponseStatus, d.DurationMS, d.Error, d.ResponseBody,
		)
	}

	_, err := exec(ctx, client, insert)
	return err
}

// deliveryWriter inserts the deliveries of a mutation in batches.
type deliveryWriter struct {
	ctx     context.Context
	tx      db.Client
	pending []*fs.WebhookDelivery
	size    int  // of the pending payloads
	total   int  // of all payloads
	full    bool // the payloads after that have only the ID of the record
}

func (w *deliveryWriter) add(webhook uuid.UUID, m *message) error {
	id, err := newID()
	if err != nil {
		return err
	}

	w.full = w.full || w.total+payloadSize(m.rest) > maxMutationSize
	delivery := &fs.WebhookDelivery{
		ID: id, WebhookID: webhook, Event: m.event, SchemaName: m.schema, RecordID: m.recordID,
		Payload: payload(id, utils.If(w.full, m.short, m.rest)), Status: statusPending, NextAttemptAt: time.Now().UnixMilli(),
	}
	size := len(delivery.Payload)
	w.pending, w.size, w.total = append(w.pending, delivery), w.size+size, w.total+size
	if len(w.pending) >= maxInsertRows || w.size >= maxInsertSize {
		return w.flush()
	}

	return nil
}

func (w *deliveryWriter) flush() error {
	if len(w.pending) == 0 {
		return nil
	}

	err := insertDeliveries(w.ctx, w.tx, w.pending...)
	w.pending, w.size = w.pending[:0], 0
	return err
}

// dueWebhooks returns the active webhooks that have a delivery to send.
func dueWebhooks(ctx context.Context, client db.Client, now time.Time) ([]*fs.Webhook, error) {
	build := sql.Dialect(client.Dialect())
	webhooks, deliveries := build.Table(fs.WebhookTable), build.Table(fs.WebhookDeliveryTable)
	query, args := build.Select(webhooks.C("id")).From(webhooks).Where(sql.And(
		sql.EQ(webhooks.C("active"), true),
		sql.Exists(build.Select(deliveries.C("id")).From(deliveries).Where(sql.And(
			sql.ColumnsEQ(deliveries.C("webhook_id"), webhooks.C("id")),
			sql.EQ(deliveries.C("status"), statusPending),
			sql.LTE(deliveries.C("next_attempt_at"), now.UnixMilli()),
		))),
	)).Query()
	rows, err := client.Query(ctx, query, args...)
	if err != nil || len(rows) == 0 {
		return nil, err
	}

	ids := make([]any, 0, len(rows))
	for _, row := range rows {
		id, err := parseID(row.Get("id"))
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}

	return db.Builder[*fs.Webhook](client).
		Where(db.In("id", ids), db.IsTrue("active")).
		Select("id", "failures").
		Get(ctx)
}

func webhooksWithSecrets(ctx context.Context, client db.Client, predicates ...*db.Predicate) ([]*fs.Webhook, error) {
	ctx = context.WithValue(ctx, fs.WebhookSecretKey, "true")
	return db.Builder[*fs.Webhook](client).Where(predicates...).Get(ctx)
}

// parseID converts the value of a UUID column, which depends on the driver.
func parseID(value any) (id uuid.UUID, err error) {
	if raw, ok := value.([16]byte); ok {
		return raw, nil
	}
	if parsed, ok := value.(uuid.UUID); ok {
		return parsed, nil
	}

	return id, id.Scan(value)
}

// claim takes up to limit due deliveries of a webhook, and returns their IDs and the
// lease. Until the lease ends, no other instance sends them. It counts as an attempt now,
// so that a delivery which ends the process is not sent forever.
//
// The rows are found before the update and changed by their primary key: a subquery in
// the update would lock ranges of the index on MySQL, and the requests that store new
// deliveries could end in a deadlock.
func claim(
	ctx context.Context,
	client db.Client,
	webhook uuid.UUID,
	limit int,
	lease time.Duration,
) ([]*fs.WebhookDelivery, error) {
	// Another instance can be faster.
	for range 3 {
		now := time.Now()
		due, err := db.Builder[*fs.WebhookDelivery](client).
			Where(
				db.EQ("webhook_id", webhook),
				db.EQ("status", statusPending),
				db.LTE("next_attempt_at", now.UnixMilli()),
			).
			Order("next_attempt_at").
			Limit(uint(limit)).
			Select("id").
			Get(ctx)
		if err != nil || len(due) == 0 {
			return nil, err
		}

		ids := utils.Map(due, func(d *fs.WebhookDelivery) any { return d.ID })
		token := uuid.NewString()
		claimed, err := exec(ctx, client, sql.Dialect(client.Dialect()).Update(fs.WebhookDeliveryTable).
			Set("lease", token).
			Set("next_attempt_at", now.Add(lease).UnixMilli()).
			Set("last_attempt_at", now.UnixMilli()).
			Add("attempts", 1).
			Where(sql.And(
				sql.In("id", ids...),
				sql.EQ("status", statusPending),
				sql.LTE("next_attempt_at", now.UnixMilli()),
			)))
		if err != nil {
			return nil, err
		}

		if claimed > 0 {
			return db.Builder[*fs.WebhookDelivery](client).
				Where(db.In("id", ids), db.EQ("lease", token)).
				Select("id", "lease").
				Get(ctx)
		}
	}

	return nil, nil
}

// updateClaimed changes a delivery, unless the lease has ended and another instance has
// it now.
func updateClaimed(ctx context.Context, client db.Client, d *fs.WebhookDelivery, set func(*sql.UpdateBuilder)) error {
	update := sql.Dialect(client.Dialect()).Update(fs.WebhookDeliveryTable).
		Set("lease", "").
		Where(sql.And(sql.EQ("id", d.ID), sql.EQ("lease", d.Lease)))
	set(update)
	_, err := exec(ctx, client, update)
	return err
}

// deleteDeliveries deletes the matching deliveries in small steps, so that they are not
// locked for long.
func deleteDeliveries(ctx context.Context, client db.Client, where func(*sql.SelectTable) *sql.Predicate) error {
	build := sql.Dialect(client.Dialect())
	for {
		table := build.Table(fs.WebhookDeliveryTable)
		query, args := build.Select(table.C("id")).From(table).Where(where(table)).Limit(500).Query()
		rows, err := client.Query(ctx, query, args...)
		if err != nil || len(rows) == 0 {
			return err
		}

		ids := make([]any, 0, len(rows))
		for _, row := range rows {
			id, err := parseID(row.Get("id"))
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}

		// Always in the same order, for other instances that delete them, too.
		slices.SortFunc(ids, func(a, b any) int { return compareIDs(a.(uuid.UUID), b.(uuid.UUID)) })
		if _, err := entdbadapter.DeleteStored(ctx, client, fs.WebhookDeliveryTable, "id", ids); err != nil {
			return fmt.Errorf("delete deliveries: %w", err)
		}
	}
}

func compareIDs(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) }
