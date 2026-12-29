package entdbadapter

import (
	"slices"
	"strings"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqlgraph"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
)

// addSums adds the sums of integers, floats and booleans to the statement, after the new
// values. The statement fails if a field cannot have the sum.
func (m *Mutation) addSums() {
	fields := &m.updateSpec.Fields
	for _, sum := range m.sums {
		column := sql.Table(m.updateSpec.Node.Table).C(sum.Column)
		field := &sqlgraph.FieldSpec{Column: sum.Column, Type: sum.Type, Value: sum.Value}
		fieldType := m.model.schema.Field(sum.Column).Type
		switch m.client.Dialect() {
		case dialect.SQLite:
			field.Value = sqliteSum(column, sum.Value, fieldType)
			fields.Set = append(fields.Set, field)
			continue
		case dialect.MySQL:
			if limit, ok := mysqlLimits[fieldType]; ok {
				field.Value = mysqlAmount(column, sum.Value, limit)
			}
		case dialect.Postgres:
			if fieldType.IsInteger() {
				field.Value = postgresAmount(sum.Value)
			}
		}
		fields.Add = append(fields.Add, field)
	}
}

// hasSumLimit reports whether the sum for a field is checked in the statement.
func hasSumLimit(fieldType schema.FieldType) bool {
	_, ok := sqliteLimits[fieldType]
	return ok || fieldType.IsInteger()
}

const float32Range = " BETWEEN -3.4028235677973362e38 AND 3.4028235677973362e38"

// sqliteLimits has the conditions for a sum by the type of the field. Integers have
// another one.
var sqliteLimits = map[schema.FieldType]string{
	schema.TypeBool:    " IN (0, 1)",
	schema.TypeFloat32: float32Range,
	schema.TypeFloat64: " BETWEEN -1.7976931348623157e308 AND 1.7976931348623157e308",
}

const mysqlOverflow = ", 0, 1.7e308) * 2"

// mysqlLimits has the text before and after a sum. It is zero for a sum that the field can
// have, and otherwise the statement fails, because the number is too large for its type,
// also without the strict mode. The column of a boolean rounds the sum, that of a float32
// is a double, and that of a uint holds numbers up to 2^64-1, which are read as int64. The
// other columns have the limits of their fields.
var mysqlLimits = map[schema.FieldType][2]string{
	schema.TypeBool:    {"ROUND(", ") IN (0, 1)" + mysqlOverflow},
	schema.TypeFloat32: {"", float32Range + mysqlOverflow},
	schema.TypeUint:    {"", " > 9223372036854775807, 9223372036854775808, 0)"},
}

func writeSum(b *sql.Builder, column string, amount any) {
	b.WriteString("COALESCE").Wrap(func(b *sql.Builder) { b.Ident(column).Comma().WriteByte('0') })
	b.WriteString(" + ").Arg(amount)
}

// sqliteSum makes the statement fail for a sum that the field cannot have: abs has no
// result for the smallest integer. SQLite stores a float for a sum beyond 64 bits.
func sqliteSum(column string, amount any, fieldType schema.FieldType) sql.Querier {
	function, limit := "", sqliteLimits[fieldType]
	if limit == "" {
		function, limit = "typeof", " = 'integer'"
	}

	return sql.ExprFunc(func(b *sql.Builder) {
		b.WriteString("CASE WHEN " + function)
		b.Wrap(func(b *sql.Builder) { writeSum(b, column, amount) })
		b.WriteString(limit + " THEN ")
		writeSum(b, column, amount)
		b.WriteString(" ELSE abs(-9223372036854775807 - 1) END")
	})
}

func mysqlAmount(column string, amount any, limit [2]string) sql.Querier {
	return sql.ExprFunc(func(b *sql.Builder) {
		b.Arg(amount).WriteString(" + IF(" + limit[0])
		writeSum(b, column, amount)
		b.WriteString(limit[1])
	})
}

// postgresAmount has a type for all amounts. Without it, the driver would refuse an amount
// that is too large for the column before the database can compute the sum.
func postgresAmount(amount any) sql.Querier {
	return sql.ExprFunc(func(b *sql.Builder) { b.Arg(amount).WriteString("::bigint") })
}

// sumError returns the error for the client if a sum is too large.
func (m *Mutation) sumError(err error) error {
	var invalid []*schema.InvalidField
	for _, sum := range m.sums {
		if !isSumTooLarge(err, sum.Column) {
			continue
		}
		if field := m.model.schema.Field(sum.Column); field.Type.IsInteger() {
			invalid = append(invalid, field.InvalidRange(integerColumn(m.client.Dialect(), field.Type)))
		} else {
			invalid = append(invalid, field.InvalidValue())
		}
	}
	if invalid == nil {
		return err
	}

	return schema.NewInputError(invalid)
}

// isSumTooLarge returns whether an error can be about the sum for the column. Only MySQL
// names the column, alone or in the expression of the sum, which also has the table.
func isSumTooLarge(err error, column string) bool {
	var (
		mysqlErr    *mysql.MySQLError
		postgresErr *pgconn.PgError
	)
	switch {
	case errors.As(err, &mysqlErr):
		return slices.Contains([]uint16{1264, 1690}, mysqlErr.Number) &&
			(strings.Contains(mysqlErr.Message, "'"+column+"'") || strings.Contains(mysqlErr.Message, ".`"+column+"`,"))
	case errors.As(err, &postgresErr):
		return postgresErr.Code == "22003"
	default:
		return strings.Contains(err.Error(), "integer overflow") // SQLite
	}
}
