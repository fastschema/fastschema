package entdbadapter

import (
	"database/sql/driver"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/schema"
	"github.com/ncruces/go-sqlite3"
)

// checkFieldValues returns an error if a value does not fit to the type of its field. It
// runs after the hooks, which can change the data, and before the first statement.
func (m *Mutation) checkFieldValues(e *entity.Entity) error {
	if m.client == nil {
		return nil
	}

	invalid := append(m.checkIntegers(e), m.checkTimes(e)...)
	if block := updateBlock(e, "$add"); block != nil {
		invalid = append(invalid, m.checkAmounts(block)...)
	}

	return schema.NewInputError(schema.MergeInvalidFields(nil, invalid))
}

// checkAmounts refuses $add for times and UUIDs, which have no sum with a number. The
// other types are up to the database: MySQL and SQLite add to a number in a text, for
// example, and apps can depend on it.
func (m *Mutation) checkAmounts(block *entity.Entity) (invalid []*schema.InvalidField) {
	for _, field := range m.model.schema.Fields {
		isRefused := field.Type == schema.TypeTime || field.Type == schema.TypeUUID
		if isRefused && getValue(block, field.Name).exists {
			invalid = append(invalid, field.InvalidAmount())
		}
	}

	return invalid
}

// checkTimes checks the values for the time fields of SQLite, which stores any value. The
// other databases refuse what is no time.
func (m *Mutation) checkTimes(e *entity.Entity) (invalid []*schema.InvalidField) {
	if m.client.Dialect() != dialect.SQLite {
		return nil
	}

	for _, field := range m.model.schema.Fields {
		if field.Type != schema.TypeTime {
			continue
		}
		for _, value := range getValues(e, field.Name) {
			// Go code can use an SQL expression as a value.
			if _, isSQL := value.value.(sql.Querier); value.exists && !isSQL && !isSQLiteTime(value.value) {
				invalid = append(invalid, field.InvalidTime())
			}
		}
	}

	return invalid
}

// isSQLiteTime reports whether SQLite reads a value as a time again, or as null. Numbers
// are seconds, parts of seconds or days. JSON only has times with four digits for the year.
func isSQLiteTime(value any) bool {
	value, err := driver.DefaultParameterConverter.ConvertValue(value)
	if err != nil {
		return false
	}

	var t time.Time
	switch v := value.(type) {
	case nil:
		return true
	case bool:
		return false // it would be stored as the first or second day
	case string:
		var ok bool
		if t, ok = parseTime(v); !ok {
			t, err = sqlite3.TimeFormatAuto.Decode(v)
		}
	default:
		t, err = sqlite3.TimeFormatAuto.Decode(v)
	}
	year := t.UTC().Year()

	return err == nil && year >= 0 && year <= 9999
}
