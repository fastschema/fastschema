package entdbadapter

import (
	"math"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/schema"
)

// integerColumn returns what can be stored for an integer field and read again. SQLite and
// PostgreSQL have no unsigned types.
func integerColumn(dialectName string, fieldType schema.FieldType) schema.IntegerColumn {
	column := schema.IntegerColumn{
		Min: math.MinInt64, Max: math.MaxInt64, Limit: math.MaxInt64, AnyType: dialectName == dialect.SQLite,
	}
	switch dialectName {
	case dialect.MySQL:
		if fieldType.IsUnsignedInteger() {
			column.Min = 0
		}
		switch fieldType {
		case schema.TypeUint64:
			column.Max, column.Limit = math.MaxUint64, math.MaxUint64
		case schema.TypeInt8:
			column.Min, column.Max = math.MinInt8, math.MaxInt8
		case schema.TypeInt16:
			column.Min, column.Max = math.MinInt16, math.MaxInt16
		case schema.TypeInt32:
			column.Min, column.Max = math.MinInt32, math.MaxInt32
		case schema.TypeUint8:
			column.Max = math.MaxUint8
		case schema.TypeUint16:
			column.Max = math.MaxUint16
		case schema.TypeUint32:
			column.Max = math.MaxUint32
		}
	case dialect.Postgres:
		switch fieldType {
		case schema.TypeInt8, schema.TypeInt16, schema.TypeUint8:
			column.Min, column.Max = math.MinInt16, math.MaxInt16
		case schema.TypeInt32, schema.TypeUint16:
			column.Min, column.Max = math.MinInt32, math.MaxInt32
		}
	}

	return column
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

		column := integerColumn(m.client.Dialect(), field.Type)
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
	amount, ok := value.(float64)
	switch {
	case !ok || amount != math.Trunc(amount) || amount < math.MinInt64 || amount >= 1<<64:
		return value
	case amount >= 1<<63:
		return uint64(amount)
	default:
		return int64(amount)
	}
}
