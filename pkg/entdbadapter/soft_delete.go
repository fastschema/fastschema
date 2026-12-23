package entdbadapter

import (
	"slices"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
)

// usesSoftDeletes reports if deleted records of the model stay in the table.
func (m *Model) usesSoftDeletes() bool {
	return m.client != nil && m.client.Config().UseSoftDeletes && m.schema.Field(entity.FieldDeletedAt) != nil
}

// withoutTrashed returns the predicates of a mutation, which must not change deleted
// records: queries do not find them either. Conditions on the time of the deletion
// choose them explicitly.
func (m *Mutation) withoutTrashed() []*db.Predicate {
	if !m.model.usesSoftDeletes() || usesDeletedAt(*m.predicates) {
		return *m.predicates
	}

	return append(slices.Clone(*m.predicates), db.Null(entity.FieldDeletedAt, true))
}

func usesDeletedAt(predicates []*db.Predicate) bool {
	return slices.ContainsFunc(predicates, func(p *db.Predicate) bool {
		return p != nil && (p.Field == entity.FieldDeletedAt || usesDeletedAt(p.And) || usesDeletedAt(p.Or))
	})
}

// setsDeletedAt reports if the update deletes or restores records.
func setsDeletedAt(data *entity.Entity) bool {
	for pair := data.First(); pair != nil; pair = pair.Next() {
		if pair.Key == entity.FieldDeletedAt {
			return true
		}
		if block, ok := pair.Value.(*entity.Entity); ok && (pair.Key == "$set" || pair.Key == "$clear") &&
			block != nil && setsDeletedAt(block) {
			return true
		}
	}

	return false
}
