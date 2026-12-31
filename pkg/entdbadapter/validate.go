package entdbadapter

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqlgraph"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/schema"
)

// maxUpdateIDs limits the parameters of an update. PostgreSQL and MySQL allow 65535.
const maxUpdateIDs = 1000

// ruleChecker checks the data of a mutation against the rules of the fields. It runs
// after the hooks, which can change the data. Setters run before them and can turn a
// value into a hash, so the checker remembers the values that the setters got.
type ruleChecker struct {
	fields  []*schema.Field
	setters map[string]*setterValue
}

// setterValue has the values of a field before and after its setter.
type setterValue struct {
	before, after fieldValues
}

// fieldValues are the plain value of a field and the one in the $set block.
type fieldValues [2]optionalValue

type optionalValue struct {
	value  any
	exists bool
}

func getValue(e *entity.Entity, name string) (v optionalValue) {
	v.value, v.exists = e.Data().Get(name)
	return v
}

func getValues(e *entity.Entity, name string) (values fieldValues) {
	values[0] = getValue(e, name)
	if block := updateBlock(e, "$set"); block != nil {
		values[1] = getValue(block, name)
	}

	return values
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
			c.setters[field.Name] = &setterValue{before: getValues(e, field.Name)}
		}
	}

	return c
}

func (c *ruleChecker) settersApplied(e *entity.Entity) {
	for name, value := range c.setters {
		value.after = getValues(e, name)
	}
}

// check returns the rules that the values of a create or an update break. It does not
// check the sums of $add, which need the values in the database.
func (c *ruleChecker) check(e *entity.Entity) (invalid []*schema.InvalidField) {
	for _, field := range c.fields {
		setter := c.setters[field.Name]
		for i, value := range getValues(e, field.Name) {
			if setter != nil && reflect.DeepEqual(value, setter.after[i]) {
				value = setter.before[i]
			}

			// Go code can use an SQL expression as a value.
			if _, isSQL := value.value.(sql.Querier); value.exists && !isSQL {
				invalid = schema.MergeInvalidFields(invalid, field.CheckValue(value.value))
			}
		}
	}

	return invalid
}

// addedFields returns the fields with rules that $add changes.
func (c *ruleChecker) addedFields(e *entity.Entity) (fields []*schema.Field, err error) {
	for _, field := range c.fields {
		if !blockHas(e, "$add", field.Name) {
			continue
		}
		// MySQL adds to the result of the expression, which is not known here.
		if blockHas(e, "$expr", field.Name) {
			return nil, fmt.Errorf("field %s has validation rules, so $add and $expr cannot be used together", field.Name)
		}
		fields = append(fields, field)
	}

	return fields, nil
}

// checkUpdate returns the fields with rules that $add changes, and the rules that other
// values break. Without such fields, broken rules are an error.
func (c *ruleChecker) checkUpdate(e *entity.Entity) (invalid []*schema.InvalidField, added []*schema.Field, err error) {
	invalid = c.check(e)
	if added, err = c.addedFields(e); err != nil {
		return nil, nil, err
	}
	if len(invalid) > 0 && len(added) == 0 {
		return nil, nil, schema.NewValidationError(invalid)
	}

	return invalid, added, nil
}

func blockHas(e *entity.Entity, block, field string) bool {
	fields := updateBlock(e, block)
	return fields != nil && getValue(fields, field).exists
}

func updateBlock(e *entity.Entity, name string) *entity.Entity {
	block, _ := e.Get(name).(*entity.Entity)
	return block
}

// updateChecked runs the update if the sums of $add do not break the rules of the
// fields. The records are locked until the end of the update, so that no other
// request can change them after the check. Only these records are updated: others
// can start to match the predicates after the check.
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

	ids, sums, err := m.checkSums(ctx, driver, e, added)
	if err != nil {
		return 0, err
	}
	if err := schema.NewValidationError(schema.MergeInvalidFields(invalid, sums)); err != nil {
		return 0, err
	}

	// A transaction of SQLite already locks the database.
	if driver.Dialect() == dialect.SQLite {
		return sqlgraph.UpdateNodes(ctx, driver, m.updateSpec)
	}

	affected := 0
	for chunk := range slices.Chunk(ids, maxUpdateIDs) {
		m.updateSpec.Predicate = func(s *sql.Selector) {
			s.Where(sql.In(s.C(m.updateSpec.Node.ID.Column), chunk...))
		}
		count, err := sqlgraph.UpdateNodes(ctx, driver, m.updateSpec)
		if err != nil {
			return 0, err
		}
		affected += count
	}

	return affected, nil
}

// checkSums also returns the primary keys of the checked records, except for SQLite.
func (m *Mutation) checkSums(
	ctx context.Context,
	driver dialect.Driver,
	e *entity.Entity,
	fields []*schema.Field,
) (ids []any, invalid []*schema.InvalidField, err error) {
	isSQLite := driver.Dialect() == dialect.SQLite
	selector := sql.Dialect(driver.Dialect()).Select().From(sql.Table(m.updateSpec.Node.Table)).WithContext(ctx)
	selector.AppendSelect(selector.C(m.updateSpec.Node.ID.Column))
	for _, field := range fields {
		selector.AppendSelect(selector.C(field.Name))
	}
	if m.updateSpec.Predicate != nil {
		m.updateSpec.Predicate(selector)
	}
	if !isSQLite {
		selector.ForUpdate()
	}

	query, args := selector.Query()
	rows := &sql.Rows{}
	if err := driver.Query(ctx, query, args, rows); err != nil {
		return nil, nil, fmt.Errorf("querying table %s: %w", m.updateSpec.Node.Table, err)
	}
	defer func() { _ = rows.Close() }()

	added, set := updateBlock(e, "$add"), updateBlock(e, "$set")
	check := func(field *schema.Field, current any) {
		invalid = schema.MergeInvalidFields(invalid, field.CheckSum(current, added.Get(field.Name)))
	}

	// MySQL adds to the new value if the update also sets or clears the field, SQLite
	// to the stored one.
	for _, field := range fields {
		isSet := false
		for _, block := range []*entity.Entity{e, set} {
			if block != nil && getValue(block, field.Name).exists {
				isSet = true
				check(field, block.Get(field.Name))
			}
		}
		if !isSet && blockHas(e, "$clear", field.Name) {
			check(field, nil)
		}
	}

	primaryField := m.model.schema.PrimaryField()
	values := make([]any, len(fields)+1)
	targets := make([]any, len(values))
	for i := range values {
		targets[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return nil, nil, err
		}
		for i, field := range fields {
			check(field, values[i+1])
		}
		if !isSQLite {
			id, err := storedID(primaryField, values[0])
			if err != nil {
				return nil, nil, err
			}
			ids = append(ids, id)
		}
	}

	return ids, invalid, rows.Err()
}

// storedID returns a primary key in the type of its field. MySQL returns some as bytes,
// and would compare them with a number as inexact floats.
func storedID(field *schema.Field, id any) (any, error) {
	text, ok := id.([]byte)
	switch {
	case !ok || field == nil || field.Type == schema.TypeBytes:
		return normalizeIDValue(field, id)
	case field.Type.IsUnsignedInteger():
		return strconv.ParseUint(string(text), 10, 64)
	case field.Type.IsInteger():
		return strconv.ParseInt(string(text), 10, 64)
	default:
		return normalizeIDValue(field, string(text))
	}
}
