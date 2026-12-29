package entdbadapter

import (
	"context"
	"slices"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/errors"
)

func isPreparer(recorder db.MutationRecorder) bool {
	_, ok := recorder.(db.MutationPreparer)
	return ok
}

// needOriginals reports whether the records must be loaded before the transaction.
func needOriginals(recorders []db.MutationRecorder) bool {
	return slices.ContainsFunc(recorders, func(recorder db.MutationRecorder) bool { return !isPreparer(recorder) })
}

// preparedMutation is what the preparers want to do after the statement.
type preparedMutation struct {
	locked  int
	records []func(ctx context.Context) error
}

// prepare locks the records of an update or a delete and calls the preparers. It returns nil
// if there are none, or for a create.
func (m *Mutation) prepare(
	ctx context.Context,
	tx EntAdapter,
	recorders []db.MutationRecorder,
	mutation *db.RecordedMutation,
	predicate func(*sql.Selector),
) (*preparedMutation, error) {
	if mutation.Action == db.MutationCreate || !slices.ContainsFunc(recorders, isPreparer) {
		return nil, nil
	}

	ids, err := m.lockRecords(ctx, tx, predicate)
	if err != nil {
		return nil, err
	}

	prepared := &preparedMutation{locked: len(ids)}
	if len(ids) == 0 {
		return prepared, nil
	}
	for _, recorder := range recorders {
		preparer, ok := recorder.(db.MutationPreparer)
		if !ok {
			continue
		}
		record, err := preparer.Prepare(mutationHookContext(ctx, tx), tx, mutation, ids)
		if err != nil {
			return nil, err
		}
		if record != nil {
			prepared.records = append(prepared.records, record)
		}
	}

	return prepared, nil
}

// lockRecords returns the primary keys of the records that match. Nothing else can change
// these records until the transaction ends. SQLite has only one transaction that writes.
func (m *Mutation) lockRecords(ctx context.Context, tx EntAdapter, predicate func(*sql.Selector)) ([]any, error) {
	builder := sql.Dialect(tx.Dialect())
	table := builder.Table(m.model.schema.Namespace)
	key := table.C(m.model.entPrimaryColumn.Name)
	// The same order everywhere avoids deadlocks between updates of several records.
	selector := builder.Select(key).From(table).OrderBy(key)
	if predicate != nil {
		predicate(selector)
	}
	if tx.Dialect() != dialect.SQLite {
		selector.ForUpdate()
	}

	query, args := selector.Query()
	if err := selector.Err(); err != nil {
		return nil, err
	}
	records, _, err := queryEntities(ctx, tx.Driver(), m.model.schema, nil, query, args)
	if err != nil {
		return nil, err
	}

	ids := make([]any, 0, len(records))
	for _, record := range records {
		ids = append(ids, record.Get(m.model.entPrimaryColumn.Name))
	}

	return ids, nil
}

// finish runs after the statement.
func (p *preparedMutation) finish(ctx context.Context, affected int) error {
	if p == nil {
		return nil
	}

	// PostgreSQL also changes a record that matches only since the others were locked.
	if affected > p.locked {
		return errors.Conflict("Another request has changed the records at the same time. Nothing is saved, try it again")
	}
	for _, record := range p.records {
		if err := record(ctx); err != nil {
			return err
		}
	}

	return nil
}
