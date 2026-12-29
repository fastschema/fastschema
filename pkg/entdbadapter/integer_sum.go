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

// addIntegerSums adds the sums to the statement, after the new values.
func (m *Mutation) addIntegerSums() {
	fields, dialectName := &m.updateSpec.Fields, m.client.Dialect()
	for _, sum := range m.integerSums {
		column := sql.Table(m.updateSpec.Node.Table).C(sum.Column)
		switch {
		case dialectName == dialect.SQLite:
			fields.Set = append(fields.Set, &sqlgraph.FieldSpec{
				Column: sum.Column, Type: sum.Type, Value: sqliteSum(column, sum.Value),
			})
		case dialectName == dialect.MySQL && m.model.schema.Field(sum.Column).Type == schema.TypeUint:
			fields.Add = append(fields.Add, &sqlgraph.FieldSpec{
				Column: sum.Column, Type: sum.Type, Value: mysqlAmount(column, sum.Value),
			})
		case dialectName == dialect.Postgres:
			fields.Add = append(fields.Add, &sqlgraph.FieldSpec{
				Column: sum.Column, Type: sum.Type, Value: postgresAmount(sum.Value),
			})
		default:
			fields.Add = append(fields.Add, sum)
		}
	}
}

func writeSum(b *sql.Builder, column string, amount any) {
	b.WriteString("COALESCE").Wrap(func(b *sql.Builder) { b.Ident(column).Comma().WriteByte('0') })
	b.WriteString(" + ").Arg(amount)
}

// sqliteSum makes the statement fail for a sum beyond 64 bits, for which SQLite would
// store a float: abs has no result for the smallest integer.
func sqliteSum(column string, amount any) sql.Querier {
	return sql.ExprFunc(func(b *sql.Builder) {
		b.WriteString("CASE typeof(")
		writeSum(b, column, amount)
		b.WriteString(") WHEN 'integer' THEN ")
		writeSum(b, column, amount)
		b.WriteString(" ELSE abs(-9223372036854775807 - 1) END")
	})
}

// mysqlAmount is what is added to a uint field. Its column holds sums up to 2^64-1, but
// they are read as int64, so a larger one than 2^63-1 would break every list. The second
// part makes such a sum too large for the column, which then refuses it.
func mysqlAmount(column string, amount any) sql.Querier {
	return sql.ExprFunc(func(b *sql.Builder) {
		b.Arg(amount).WriteString(" + IF(")
		writeSum(b, column, amount)
		b.WriteString(" > 9223372036854775807, 9223372036854775808, 0)")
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
	for _, sum := range m.integerSums {
		if isSumTooLarge(err, sum.Column) {
			field := m.model.schema.Field(sum.Column)
			invalid = append(invalid, field.InvalidRange(integerColumn(m.client.Dialect(), field.Type)))
		}
	}
	if invalid == nil {
		return err
	}

	return schema.NewInputError(invalid)
}

// isSumTooLarge returns whether an error can be about the sum for the column. Only MySQL
// names the column.
func isSumTooLarge(err error, column string) bool {
	var (
		mysqlErr    *mysql.MySQLError
		postgresErr *pgconn.PgError
	)
	switch {
	case errors.As(err, &mysqlErr):
		return slices.Contains([]uint16{1264, 1690}, mysqlErr.Number) &&
			(strings.Contains(mysqlErr.Message, "'"+column+"'") || strings.Contains(mysqlErr.Message, "`"+column+"`"))
	case errors.As(err, &postgresErr):
		return postgresErr.Code == "22003"
	default:
		return strings.Contains(err.Error(), "integer overflow") // SQLite
	}
}
