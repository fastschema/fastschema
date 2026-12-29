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

// addIntegerSums adds the sums to the statement. They come last, and replace a new value
// of the same field.
func (m *Mutation) addIntegerSums() {
	dialectName := m.client.Dialect()
	for _, sum := range m.integerSums {
		checked := sqliteSum
		switch {
		case dialectName == dialect.SQLite:
		case dialectName == dialect.MySQL && m.model.schema.Field(sum.Column).Type == schema.TypeUint:
			checked = mysqlSum
		default:
			m.updateSpec.Fields.Add = append(m.updateSpec.Fields.Add, sum)
			continue
		}

		m.updateSpec.Fields.Set = append(m.updateSpec.Fields.Set, &sqlgraph.FieldSpec{
			Column: sum.Column,
			Type:   sum.Type,
			Value: sql.ExprFunc(func(b *sql.Builder) {
				checked(b, func() {
					b.WriteString("COALESCE").Wrap(func(b *sql.Builder) {
						b.Ident(sql.Table(m.updateSpec.Node.Table).C(sum.Column)).Comma().WriteByte('0')
					})
					b.WriteString(" + ").Arg(sum.Value)
				})
			}),
		})
	}
}

// sqliteSum makes the statement fail for a sum beyond 64 bits, for which SQLite would
// store a float: abs has no result for the smallest integer.
func sqliteSum(b *sql.Builder, sum func()) {
	b.WriteString("CASE typeof(")
	sum()
	b.WriteString(") WHEN 'integer' THEN ")
	sum()
	b.WriteString(" ELSE abs(-9223372036854775807 - 1) END")
}

// mysqlSum makes the statement fail for a sum that the column can hold, but that is too
// large for the type which reads it. It is made too large for the column too.
func mysqlSum(b *sql.Builder, sum func()) {
	sum()
	b.WriteString(" + IF(")
	sum()
	b.WriteString(" > 9223372036854775807, 9223372036854775808, 0)")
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
