package entdbadapter

import (
	"context"
	"fmt"
	"reflect"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqlgraph"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/schema"
)

// ruleChecker checks the data of a mutation against the rules of the fields. It runs
// after the hooks, which can change the data. Setters run before them and can turn a
// value into a hash, so the checker remembers the values that the setters got.
type ruleChecker struct {
	fields  []*schema.Field
	setters map[string]*setterValue
}

// setterValue is the value of a field before and after its setter.
type setterValue struct {
	before, after optionalValue
}

type optionalValue struct {
	value  any
	exists bool
}

func getValue(e *entity.Entity, name string) (v optionalValue) {
	v.value, v.exists = e.Data().Get(name)
	return v
}

func newRuleChecker(s *schema.Schema, e *entity.Entity) *ruleChecker {
	c := &ruleChecker{}
	for _, field := range s.Fields {
		if field.Validation == nil {
			continue
		}

		c.fields = append(c.fields, field)
		if field.Setter != "" {
			if c.setters == nil {
				c.setters = map[string]*setterValue{}
			}
			c.setters[field.Name] = &setterValue{before: getValue(e, field.Name)}
		}
	}

	return c
}

func (c *ruleChecker) settersApplied(e *entity.Entity) {
	for name, value := range c.setters {
		value.after = getValue(e, name)
	}
}

// check returns the rules that the values of a create or an update break. It does not
// check the sums of $add, which need the values in the database.
func (c *ruleChecker) check(e *entity.Entity) (invalid []*schema.InvalidField) {
	for _, field := range c.fields {
		value := getValue(e, field.Name)
		if setter := c.setters[field.Name]; setter != nil && reflect.DeepEqual(value, setter.after) {
			value = setter.before
		}

		values := []optionalValue{value}
		if block := updateBlock(e, "$set"); block != nil {
			values = append(values, getValue(block, field.Name))
		}

		for _, value := range values {
			// Go code can use an SQL expression as a value.
			if _, isSQL := value.value.(sql.Querier); value.exists && !isSQL {
				invalid = schema.MergeInvalidFields(invalid, field.CheckValue(value.value))
			}
		}
	}

	return invalid
}

// addedFields returns the fields with rules that $add changes.
func (c *ruleChecker) addedFields(e *entity.Entity) (fields []*schema.Field) {
	block := updateBlock(e, "$add")
	if block == nil {
		return nil
	}

	for _, field := range c.fields {
		if getValue(block, field.Name).exists {
			fields = append(fields, field)
		}
	}

	return fields
}

func updateBlock(e *entity.Entity, name string) *entity.Entity {
	block, _ := e.Get(name).(*entity.Entity)
	return block
}

// updateChecked runs the update if the sums of $add do not break the rules of the
// fields. The records are locked until the end of the update, so that no other
// request can change them after the check.
func (m *Mutation) updateChecked(
	ctx context.Context,
	driver dialect.Driver,
	e *entity.Entity,
	added []*schema.Field,
	invalid []*schema.InvalidField,
) (int, error) {
	if _, inTx := driver.(*TxDriver); !inTx {
		tx, err := driver.Tx(ctx)
		if err != nil {
			return 0, err
		}

		affected, err := m.updateChecked(ctx, &TxDriver{driver: driver, dialectTx: tx}, e, added, invalid)
		if err != nil {
			_ = tx.Rollback()
			return 0, err
		}

		return affected, tx.Commit()
	}

	sums, err := m.checkSums(ctx, driver, e, added)
	if err != nil {
		return 0, err
	}
	if err := schema.NewValidationError(schema.MergeInvalidFields(invalid, sums)); err != nil {
		return 0, err
	}

	return sqlgraph.UpdateNodes(ctx, driver, m.updateSpec)
}

func (m *Mutation) checkSums(
	ctx context.Context,
	driver dialect.Driver,
	e *entity.Entity,
	fields []*schema.Field,
) (invalid []*schema.InvalidField, err error) {
	selector := sql.Dialect(driver.Dialect()).Select().From(sql.Table(m.updateSpec.Node.Table)).WithContext(ctx)
	for _, field := range fields {
		selector.AppendSelect(selector.C(field.Name))
	}
	if m.updateSpec.Predicate != nil {
		m.updateSpec.Predicate(selector)
	}
	// A transaction of SQLite already locks the database.
	if driver.Dialect() != dialect.SQLite {
		selector.ForUpdate()
	}

	query, args := selector.Query()
	rows := &sql.Rows{}
	if err := driver.Query(ctx, query, args, rows); err != nil {
		return nil, fmt.Errorf("querying table %s: %w", m.updateSpec.Node.Table, err)
	}
	defer func() { _ = rows.Close() }()

	added, set := updateBlock(e, "$add"), updateBlock(e, "$set")
	check := func(field *schema.Field, current any) {
		invalid = schema.MergeInvalidFields(invalid, field.CheckSum(current, added.Get(field.Name)))
	}

	// MySQL adds to the new value if the update also sets the field.
	for _, block := range []*entity.Entity{e, set} {
		for _, field := range fields {
			if block != nil && getValue(block, field.Name).exists {
				check(field, block.Get(field.Name))
			}
		}
	}

	values := make([]any, len(fields))
	targets := make([]any, len(fields))
	for i := range values {
		targets[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		for i, field := range fields {
			check(field, values[i])
		}
	}

	return invalid, rows.Err()
}
