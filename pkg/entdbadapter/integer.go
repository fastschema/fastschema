package entdbadapter

import (
	"math"
	"strings"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqlgraph"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
)

func integerColumn(dialectName string) schema.IntegerColumn {
	return schema.IntegerColumn{
		Max:     utils.If[uint64](dialectName == dialect.MySQL, math.MaxUint64, math.MaxInt64),
		AnyType: dialectName == dialect.SQLite,
	}
}

// checkIntegers returns an error if a value for an integer field is no whole number, or
// too large for its column. It runs after the hooks, which can change the data.
func (m *Mutation) checkIntegers(e *entity.Entity) error {
	if m.client == nil {
		return nil
	}

	var invalid []*schema.InvalidField
	for _, field := range m.model.schema.Fields {
		if !field.Type.IsInteger() {
			continue
		}

		column := integerColumn(m.client.Dialect())
		amount := column
		amount.AnyType = false // only numbers can be added
		if rules := field.Validation; rules != nil && (rules.Min != "" || rules.Max != "") {
			column.AnyType = false // these rules refuse a text that is no number
		}

		for _, value := range getValues(e, field.Name) {
			// Go code can use an SQL expression as a value.
			if _, isSQL := value.value.(sql.Querier); value.exists && !isSQL {
				invalid = append(invalid, nonNil(field.CheckInteger(column, value.value))...)
			}
		}
		if block := updateBlock(e, "$add"); block != nil {
			invalid = append(invalid, nonNil(field.CheckInteger(amount, block.Get(field.Name)))...)
		}
	}

	return schema.NewInputError(schema.MergeInvalidFields(nil, invalid))
}

// storedInteger converts a text for an integer column of SQLite, which would read some
// integers as floats with other digits.
func storedInteger(dialectName string, field *schema.Field, value any) any {
	if dialectName != dialect.SQLite || !field.Type.IsInteger() {
		return value
	}

	return schema.ExactInteger(value)
}

func nonNil(invalid *schema.InvalidField) []*schema.InvalidField {
	if invalid == nil {
		return nil
	}

	return []*schema.InvalidField{invalid}
}

// wholeAmount returns the number to add to an integer field as an integer. The numbers
// of JSON are floats, and the sum with a float loses digits.
func wholeAmount(value any) any {
	if amount, ok := value.(float64); ok && math.Abs(amount) < 1<<63 && amount == math.Trunc(amount) {
		return int64(amount)
	}

	return value
}

// errSumTooLarge is a part of the error of SQLite for the last case of integerSum.
const errSumTooLarge = "integer overflow"

// integerSum adds to an integer column of SQLite, which would store a float for a sum
// beyond 64 bits. The statement fails instead: abs has no result for the smallest integer.
func integerSum(table, column string, amount any) sql.Querier {
	return sql.ExprFunc(func(b *sql.Builder) {
		sum := func() {
			b.WriteString("COALESCE").Wrap(func(b *sql.Builder) {
				b.Ident(sql.Table(table).C(column)).Comma().WriteByte('0')
			})
			b.WriteString(" + ").Arg(amount)
		}
		b.WriteString("CASE typeof(")
		sum()
		b.WriteString(") WHEN 'integer' THEN ")
		sum()
		b.WriteString(" ELSE abs(-9223372036854775807 - 1) END")
	})
}

// addIntegerSums adds the sums to the statement. They come last, like those of other
// databases, and replace a new value of the same field.
func (m *Mutation) addIntegerSums() {
	for _, sum := range m.integerSums {
		m.updateSpec.Fields.Set = append(m.updateSpec.Fields.Set, &sqlgraph.FieldSpec{
			Column: sum.Column,
			Type:   sum.Type,
			Value:  integerSum(m.updateSpec.Node.Table, sum.Column, sum.Value),
		})
	}
}

// sumError returns the error for the client if a sum is too large.
func (m *Mutation) sumError(err error) error {
	if len(m.integerSums) == 0 || !strings.Contains(err.Error(), errSumTooLarge) {
		return err
	}

	invalid := make([]*schema.InvalidField, 0, len(m.integerSums))
	for _, sum := range m.integerSums {
		field := m.model.schema.Field(sum.Column)
		invalid = append(invalid, field.InvalidRange(integerColumn(m.client.Dialect())))
	}

	return schema.NewInputError(invalid)
}
