package webhookservice

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/schema"
)

// readSize is how many records are read again at once.
const readSize = 500

// withoutValues has the end of a context, but not its values.
type withoutValues struct{ context.Context }

func (withoutValues) Value(any) any { return nil }

// readContext is the context to read the records of a mutation. A getter must not see
// the user of the request, who may read more or less than others: it gets the same
// answer as for a request without a user. The hooks still get the transaction.
type readContext struct{ context.Context }

func newReadContext(ctx context.Context, tx db.Client) readContext {
	return readContext{db.ContextWithTx(withoutValues{ctx}, tx)}
}

func (readContext) User() *fs.User { return nil }

type recordFn func(id any, data *entity.Entity, changed []string) error

// eachRecord calls fn for the records of a mutation, with the data that a client without
// a user would get: without relations and without the fields that a getter hides. The
// data is nil if a getter fails.
func (ws *WebhookService) eachRecord(
	ctx context.Context,
	tx db.Client,
	mutation *db.RecordedMutation,
	fn recordFn,
) error {
	s := mutation.Schema
	switch mutation.Action {
	case db.MutationCreate:
		records := ws.readRecords(ctx, tx, s, []any{mutation.ID})
		return fn(mutation.ID, records[fmt.Sprint(mutation.ID)], nil)
	case db.MutationDelete:
		if !hasGetters(s) {
			for _, record := range mutation.Originals {
				if err := fn(recordID(s, record), withoutSecrets(s, record), nil); err != nil {
					return err
				}
			}
			return nil
		}
	}

	relations := changedRelations(s, mutation.Data)
	for originals := range slices.Chunk(mutation.Originals, readSize) {
		ids := make([]any, 0, len(originals))
		for _, original := range originals {
			ids = append(ids, recordID(s, original))
		}

		records := ws.readRecords(ctx, tx, s, ids)
		for i, original := range originals {
			record, found := records[fmt.Sprint(ids[i])]
			if !found {
				continue // another request has deleted it
			}

			var changed []string
			if mutation.Action == db.MutationUpdate {
				changed = append(changedFields(s, original, record, mutation.Data), relations...)
			}
			if err := fn(ids[i], record, changed); err != nil {
				return err
			}
		}
	}

	return nil
}

// readRecords returns the records by their ID. All of them are nil if they cannot be
// read. If the reason is the database, storing the deliveries fails, too.
func (ws *WebhookService) readRecords(
	ctx context.Context,
	tx db.Client,
	s *schema.Schema,
	ids []any,
) map[string]*entity.Entity {
	records := make(map[string]*entity.Entity, len(ids))
	model, err := tx.Model(s.Name)
	if err == nil {
		var found []*entity.Entity
		found, err = model.Query(db.In(s.PrimaryKeyName(), ids)).WithTrashed().Get(newReadContext(ctx, tx))
		for _, record := range found {
			records[fmt.Sprint(recordID(s, record))] = withoutSecrets(s, record)
		}
	}
	if err != nil {
		ws.app.Logger().Warn(fmt.Sprintf("webhook: records of %s cannot be read, their events have only the ID: %v", s.Name, err))
		for _, id := range ids {
			records[fmt.Sprint(id)] = nil
		}
	}

	return records
}

func recordID(s *schema.Schema, record *entity.Entity) any {
	if id := record.Get(s.PrimaryKeyName()); id != nil {
		return id
	}

	return record.ID()
}

// withoutSecrets removes the password of a user, as the content API does. The getter of
// the field can be replaced by the schema file of the app.
func withoutSecrets(s *schema.Schema, record *entity.Entity) *entity.Entity {
	if s.Name == "user" {
		record.Delete("password")
	}

	return record
}

func hasGetters(s *schema.Schema) bool {
	return s.Name == "user" || slices.ContainsFunc(s.Fields, func(f *schema.Field) bool { return f.Getter != "" })
}

// changedFields returns the visible fields with another value than before. The value of
// a getter can depend on the user, so it counts only if the update has the field.
func changedFields(s *schema.Schema, before, after, data *entity.Entity) []string {
	changed := []string{}
	if after == nil {
		return changed
	}

	for pair := after.First(); pair != nil; pair = pair.Next() {
		if pair.Key == entity.FieldUpdatedAt {
			continue
		}

		field := s.Field(pair.Key)
		if field != nil && field.Type.IsRelationType() {
			continue
		}
		if field != nil && field.Getter != "" && !updates(data, pair.Key) {
			continue
		}
		if !equalValues(before.Get(pair.Key), pair.Value) {
			changed = append(changed, pair.Key)
		}
	}

	return changed
}

// changedRelations returns the relations that are a part of the update. Whether they had
// the same records before is not known.
func changedRelations(s *schema.Schema, data *entity.Entity) []string {
	relations := []string{}
	for _, field := range s.Fields {
		if field.Type.IsRelationType() && updates(data, field.Name) {
			relations = append(relations, field.Name)
		}
	}

	return relations
}

// updates reports whether the data of an update has the field.
func updates(data *entity.Entity, field string) bool {
	if data == nil {
		return false
	}
	if _, ok := data.Data().Get(field); ok {
		return true
	}

	for _, block := range []string{"$set", "$add", "$clear", "$expr"} {
		if fields, ok := data.Get(block).(*entity.Entity); ok {
			if _, ok := fields.Data().Get(field); ok {
				return true
			}
		}
	}

	return false
}

func equalValues(a, b any) bool {
	switch a := a.(type) {
	case nil:
		return b == nil
	case string:
		b, ok := b.(string)
		return ok && a == b
	case time.Time:
		b, ok := b.(time.Time)
		return ok && a.Equal(b)
	}

	before, errBefore := json.Marshal(a)
	after, errAfter := json.Marshal(b)
	return errBefore == nil && errAfter == nil && bytes.Equal(before, after)
}
