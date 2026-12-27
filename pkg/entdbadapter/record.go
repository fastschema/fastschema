package entdbadapter

import (
	"context"
	"errors"
	"slices"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
)

// errNothingDeleted undoes what is recorded about a delete that found no records.
var errNothingDeleted = errors.New("nothing was deleted")

// recorders returns the recorders that need the mutation.
func (m *Mutation) recorders(action db.MutationAction) []db.MutationRecorder {
	if m.client == nil {
		return nil
	}

	hooks := m.client.Hooks()
	if hooks == nil || len(hooks.Recorders) == 0 {
		return nil
	}

	return utils.Filter(hooks.Recorders, func(r db.MutationRecorder) bool {
		return r.Records(m.model.schema, action)
	})
}

// recordedOriginals returns the records for the recorders. The hooks before the mutation
// can have changed its predicates after the records were loaded.
func (m *Mutation) recordedOriginals(
	ctx context.Context,
	recorders []db.MutationRecorder,
	before []*db.Predicate,
	originals []*entity.Entity,
) ([]*entity.Entity, error) {
	if len(recorders) == 0 || slices.Equal(before, *m.predicates) {
		return originals, nil
	}

	return m.model.Query(*m.predicates...).Get(ctx)
}

// record runs the statement of a mutation and the recorders in one transaction. The
// statement returns the number of the affected records, and sets the ID of a new one.
func (m *Mutation) record(
	ctx context.Context,
	recorders []db.MutationRecorder,
	mutation *db.RecordedMutation,
	statement func(driver dialect.Driver) (int, error),
) (affected int, err error) {
	entAdapter, ok := m.client.(EntAdapter)
	if !ok {
		return 0, errors.New("client is not an ent adapter")
	}

	if len(recorders) == 0 {
		return statement(entAdapter.Driver())
	}

	mutation.Schema = m.model.schema
	for _, recorder := range recorders {
		if observer, ok := recorder.(db.MutationObserver); ok {
			defer observer.Begin(mutation)()
		}
	}

	err = db.WithTx(m.client, ctx, func(tx db.Client) error {
		txAdapter, ok := tx.(EntAdapter)
		if !ok {
			return errors.New("client is not an ent adapter")
		}

		recordAll := func() error {
			for _, recorder := range recorders {
				if err := recorder.Record(mutationHookContext(ctx, tx), tx, mutation); err != nil {
					return err
				}
			}
			return nil
		}

		// The recorders can still read the records before a delete.
		if mutation.Action == db.MutationDelete {
			if err := recordAll(); err != nil {
				return err
			}
			if affected, err = statement(txAdapter.Driver()); err == nil && affected == 0 {
				return errNothingDeleted
			}
			return err
		}

		if affected, err = statement(txAdapter.Driver()); err != nil {
			return err
		}
		return recordAll()
	})
	if errors.Is(err, errNothingDeleted) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}

	return affected, nil
}
