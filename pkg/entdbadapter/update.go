package entdbadapter

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqlgraph"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/expr"
	"github.com/fastschema/fastschema/pkg/utils"
)

// Update updates the entity and returns the updated entity
func (m *Mutation) Update(ctx context.Context, e *entity.Entity) (affected int, err error) {
	if m.model == nil || m.model.schema == nil {
		return 0, fmt.Errorf("model or schema %s not found", m.model.name)
	}

	entAdapter, ok := m.client.(EntAdapter)
	if !ok {
		return 0, errors.New("client is not an ent adapter")
	}

	values := newRuleChecker(m.model.schema, e)
	if err := m.model.schema.ApplyUpdateSetters(ctx, e, expr.Config{
		DB: func() expr.DBLike {
			return m.client
		},
	}); err != nil {
		return 0, err
	}
	values.settersApplied(e)

	action := utils.If(m.softDelete, db.MutationDelete, db.MutationUpdate)
	recorders := m.recorders(action)

	var originalEntities []*entity.Entity
	if m.client != nil {
		hooks := m.client.Hooks()
		if len(hooks.PostDBUpdate) > 0 || needOriginals(recorders) {
			originalEntities, err = m.model.Query(*m.predicates...).Get(ctx)
			if err != nil {
				return 0, err
			}
		}
	}

	before := slices.Clone(*m.predicates)
	if err := runPreDBUpdateHooks(ctx, m.client, m.model.schema, m.predicates, e); err != nil {
		return 0, err
	}
	recordedOriginals, err := m.recordedOriginals(ctx, recorders, before, originalEntities)
	if err != nil {
		return 0, err
	}

	if err := m.checkFieldValues(e); err != nil {
		return 0, err
	}
	invalid, added, err := values.checkUpdate(e)
	if err != nil {
		return 0, err
	}

	m.updateSpec = &sqlgraph.UpdateSpec{
		Node: &sqlgraph.NodeSpec{
			Table: m.model.schema.Namespace,
			// Columns: []string{},
			ID: &sqlgraph.FieldSpec{
				Column: m.model.entPrimaryColumn.Name,
				Type:   m.model.entPrimaryColumn.Type,
			},
		},
		Fields: sqlgraph.FieldMut{
			Set:   []*sqlgraph.FieldSpec{},
			Add:   []*sqlgraph.FieldSpec{},
			Clear: []*sqlgraph.FieldSpec{},
		},
		Edges: sqlgraph.EdgeMut{
			Add:   []*sqlgraph.EdgeSpec{},
			Clear: []*sqlgraph.EdgeSpec{},
		},
	}

	predicates := *m.predicates
	if !setsDeletedAt(e) {
		predicates = m.withoutTrashed()
	}
	if len(predicates) > 0 {
		sqlPredicatesFn, err := createEntPredicates(entAdapter, m.model, predicates)
		if err != nil {
			return 0, err
		}
		m.updateSpec.Predicate = func(s *sql.Selector) {
			s.Where(sql.And(sqlPredicatesFn(s)...))
		}
	}

	if err := m.processUpdateFields(entAdapter, e); err != nil {
		return 0, err
	}

	hasFieldsUpdate := len(m.updateSpec.Fields.Set) > 0 ||
		len(m.updateSpec.Fields.Add) > 0 ||
		len(m.updateSpec.Fields.Clear) > 0 ||
		len(m.updateSpec.Modifiers) > 0 ||
		m.shouldUpdateTimestamps
	if hasFieldsUpdate && !m.model.schema.DisableTimestamp {
		m.updateSpec.Modifiers = append(m.updateSpec.Modifiers, func(u *sql.UpdateBuilder) {
			u.Set(entity.FieldUpdatedAt, NOW(m.client.Dialect()))
		})
	}

	affected, err = m.record(ctx, recorders, &db.RecordedMutation{
		Action:    action,
		Data:      e,
		Originals: recordedOriginals,
	}, m.updateSpec.Predicate, func(driver dialect.Driver) (int, error) {
		if len(added) > 0 {
			return m.updateChecked(ctx, driver, e, added, invalid)
		}
		return sqlgraph.UpdateNodes(ctx, driver, m.updateSpec)
	})
	if err != nil {
		return 0, m.sumError(err)
	}

	if m.autoCommit {
		if err = m.client.Commit(); err != nil {
			return 0, err
		}
	}

	return affected, runPostDBUpdateHooks(
		ctx,
		m.client,
		m.model.schema,
		m.predicates,
		e,
		originalEntities,
		affected,
	)
}

// processUpdateFields adds the plain values and the blocks to the statement.
func (m *Mutation) processUpdateFields(entAdapter EntAdapter, e *entity.Entity) error {
	for pair := e.First(); pair != nil; pair = pair.Next() {
		switch pair.Key {
		case "$add":
			if err := m.ProcessUpdateBlockAdd(entAdapter, pair.Value); err != nil {
				return err
			}
			continue
		case "$clear":
			if err := m.ProcessUpdateBlockClear(entAdapter, pair.Value); err != nil {
				return err
			}
			continue
		case "$expr":
			if err := m.ProcessUpdateBlockExpr(entAdapter, pair.Value); err != nil {
				return err
			}
			continue
		case "$set":
			if err := m.ProcessUpdateBlockSet(entAdapter, pair.Value); err != nil {
				return err
			}
			continue
		}

		if err := m.ProcessUpdateFieldSet(entAdapter, pair.Key, pair.Value); err != nil {
			return err
		}
	}

	m.addSums()

	return nil
}

// ProcessUpdateBlockExpr processes the $expr block
//
//	The values are written to the query as raw SQL and must come from trusted code.
func (m *Mutation) ProcessUpdateBlockExpr(entAdapter EntAdapter, fieldValue any) error {
	if expr, ok := fieldValue.(*entity.Entity); ok {
		for pair := expr.First(); pair != nil; pair = pair.Next() {
			if err := m.ProcessFieldExpr(entAdapter, pair.Key, pair.Value); err != nil {
				return err
			}
		}
	}

	return nil
}

// ProcessFieldExpr processes a field in the $expr block
func (m *Mutation) ProcessFieldExpr(entAdapter EntAdapter, k string, v any) error {
	expression, ok := v.(string)
	if !ok {
		return fmt.Errorf("field $expr.%s error: expression must be a string, got %T", k, v)
	}

	m.updateSpec.Modifiers = append(m.updateSpec.Modifiers, func(u *sql.UpdateBuilder) {
		u.Set(k, sql.Expr(expression))
	})

	return nil
}

// ProcessUpdateBlockAdd processes the $add block
func (m *Mutation) ProcessUpdateBlockAdd(entAdapter EntAdapter, fieldValue any) error {
	if expr, ok := fieldValue.(*entity.Entity); ok {
		for pair := expr.First(); pair != nil; pair = pair.Next() {
			if isEmptyEntities(pair.Value) {
				continue
			}

			if err := m.ProcessFieldAdd(entAdapter, pair.Key, pair.Value); err != nil {
				return err
			}
		}
	}

	return nil
}

// ProcessFieldAdd processes a field in the $add block
func (m *Mutation) ProcessFieldAdd(entAdapter EntAdapter, k string, v any) error {
	c, err := m.model.Column(k)

	if err != nil {
		return fmt.Errorf("field $add.%s error: %w", k, err)
	}

	relation := c.field.Relation

	if relation == nil {
		if !utils.IsNumber(v) {
			return fmt.Errorf("field %s=%v is not a number", k, v)
		}

		spec := &sqlgraph.FieldSpec{Column: c.entColumn.Name, Type: c.entColumn.Type, Value: v}
		if c.field.Type.IsInteger() {
			spec.Value = wholeAmount(v)
		}
		if hasSumLimit(c.field.Type) {
			m.sums = append(m.sums, spec)
		} else {
			m.updateSpec.Fields.Add = append(m.updateSpec.Fields.Add, spec)
		}
	} else {
		entitiesID, err := m.GetRelationEntityIDs(k, v)
		if err != nil {
			return err
		}

		// if relation is not m2m and is not owner, update timestamps
		if !relation.Type.IsM2M() && !relation.Owner {
			m.shouldUpdateTimestamps = true
		}

		addSpec, err := entAdapter.NewEdgeSpec(relation, entitiesID)
		if err != nil {
			return fmt.Errorf("field $add.%s error: %w", k, err)
		}

		m.updateSpec.Edges.Add = append(m.updateSpec.Edges.Add, addSpec)
	}

	return nil
}

// ProcessUpdateBlockClear processes the $clear block
func (m *Mutation) ProcessUpdateBlockClear(entAdapter EntAdapter, fieldValue any) error {
	if expr, ok := fieldValue.(*entity.Entity); ok {
		for pair := expr.First(); pair != nil; pair = pair.Next() {
			if isEmptyEntities(pair.Value) {
				continue
			}

			if err := m.ProcessFieldClear(entAdapter, pair.Key, pair.Value); err != nil {
				return err
			}
		}
	}

	return nil
}

// ProcessFieldClear processes a field in the $clear block
func (m *Mutation) ProcessFieldClear(entAdapter EntAdapter, k string, v any) error {
	c, err := m.model.Column(k)
	if err != nil {
		return fmt.Errorf("field $clear.%s error: %w", k, err)
	}

	relation := c.field.Relation

	if relation == nil {
		m.updateSpec.Fields.Clear = append(m.updateSpec.Fields.Clear, &sqlgraph.FieldSpec{
			Column: c.entColumn.Name,
			Type:   c.entColumn.Type,
		})
	} else {
		var entitiesID []driver.Value
		var err error
		if valueBool, ok := v.(bool); ok {
			if !valueBool {
				return fmt.Errorf("field $clear.%s: if boolean is used, it must be true", k)
			}
		} else {
			entitiesID, err = m.GetRelationEntityIDs(k, v)
			if err != nil {
				return err
			}
		}

		// if relation is not m2m and is not owner, update timestamps
		if !relation.Type.IsM2M() && !relation.Owner {
			m.shouldUpdateTimestamps = true
		}

		clearSpec, err := entAdapter.NewEdgeSpec(relation, entitiesID)
		if err != nil {
			return fmt.Errorf("field $clear.%s error: %w", k, err)
		}

		m.updateSpec.Edges.Clear = append(m.updateSpec.Edges.Clear, clearSpec)
	}

	return nil
}

// ProcessUpdateBlockSet processes the $set block
func (m *Mutation) ProcessUpdateBlockSet(entAdapter EntAdapter, fieldValue any) error {
	if expr, ok := fieldValue.(*entity.Entity); ok {
		for pair := expr.First(); pair != nil; pair = pair.Next() {
			if err := m.ProcessUpdateFieldSet(entAdapter, pair.Key, pair.Value); err != nil {
				return err
			}
		}
	}

	return nil
}

// ProcessUpdateFieldSet processes a field in the $set block
//
//	This function handles both scalar fields and relations.
//	For relations, it clears existing edges and adds new ones.
func (m *Mutation) ProcessUpdateFieldSet(entAdapter EntAdapter, k string, v any) error {
	c, err := m.model.Column(k)
	if err != nil {
		return fmt.Errorf("field $set.%s error: %w", k, err)
	}

	relation := c.field.Relation

	if relation == nil {
		if v, err = storedTime(entAdapter.Dialect(), c.field, v); err != nil {
			return err
		}

		m.updateSpec.Fields.Set = append(m.updateSpec.Fields.Set, &sqlgraph.FieldSpec{
			Column: c.entColumn.Name,
			Type:   c.entColumn.Type,
			Value:  storedInteger(entAdapter.Dialect(), c.field, v),
		})
	} else {
		if nested, ok := v.(*entity.Entity); ok {
			clearVal := nested.Get("$clear", nil)
			addVal := nested.Get("$add", nil)
			handledKeys := 0
			if clearVal != nil {
				handledKeys++
			}
			if addVal != nil {
				handledKeys++
			}

			// Only short-circuit when the nested payload contains exclusively $clear/$add keys
			if handledKeys > 0 && nested.Data().Len() == handledKeys {
				// An empty list clears nothing, but without IDs all edges are cleared.
				if clearVal != nil && !isEmptyEntities(clearVal) {
					if err := m.ProcessFieldClear(entAdapter, k, clearVal); err != nil {
						return err
					}
				}

				if addVal != nil && !isEmptyEntities(addVal) {
					if err := m.ProcessFieldAdd(entAdapter, k, addVal); err != nil {
						return err
					}
				}

				return nil
			}
		}

		entityIDs, err := m.GetRelationEntityIDs(k, v)
		if err != nil {
			return err
		}

		if len(entityIDs) == 0 {
			return nil
		}

		// if relation is not m2m and is not owner, update timestamps
		if !relation.Type.IsM2M() && !relation.Owner {
			m.shouldUpdateTimestamps = true
		}

		// currently, ent does not support setting edges.
		// so we need to clear and add the edges
		clearSpec, err := entAdapter.NewEdgeSpec(relation, nil)
		if err != nil {
			return fmt.Errorf("field $set.%s clearSpec error: %w", k, err)
		}

		addSpec, err := entAdapter.NewEdgeSpec(relation, entityIDs)
		if err != nil {
			return fmt.Errorf("field $set.%s addSpec error: %w", k, err)
		}

		m.updateSpec.Edges.Clear = append(m.updateSpec.Edges.Clear, clearSpec)
		m.updateSpec.Edges.Add = append(m.updateSpec.Edges.Add, addSpec)
	}

	return nil
}

func isEmptyEntities(value any) bool {
	entities, ok := value.([]*entity.Entity)
	return ok && len(entities) == 0
}
