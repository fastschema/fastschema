package entdbadapter

import (
	"fmt"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/schema"
	"github.com/ncruces/go-sqlite3"
)

// parseTime returns the time of a string in one of the formats that the API accepts.
// Without a time zone, it is in UTC.
func parseTime(value string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339, time.DateTime} {
		if t, err := time.Parse(layout, value); err == nil {
			return t.UTC(), true
		}
	}

	return time.Time{}, false
}

// storedTime converts a value for a time column. MySQL refuses the format of JSON,
// and SQLite stores any text, which it can only compare in a single format.
func storedTime(dialectName string, field *schema.Field, value any) (any, error) {
	if field.Type != schema.TypeTime || dialectName == dialect.Postgres {
		return value, nil
	}

	switch v := value.(type) {
	case time.Time:
		return v.UTC(), nil
	case string:
		if t, ok := parseTime(v); ok {
			return t, nil
		}
		if dialectName == dialect.SQLite {
			// A record with another value could not be read again.
			t, err := sqlite3.TimeFormatAuto.Decode(v)
			if err != nil {
				return nil, fmt.Errorf("invalid time %q for field %s", v, field.Name)
			}
			return t.UTC(), nil
		}
	}

	return value, nil
}

var sqliteTimeOperators = map[db.OperatorType]string{
	db.OpEQ:  "=",
	db.OpNEQ: "<>",
	db.OpGT:  ">",
	db.OpGTE: ">=",
	db.OpLT:  "<",
	db.OpLTE: "<=",
	db.OpIN:  "IN",
	db.OpNIN: "NOT IN",
}

// createTimePredicate compares a time column. It returns nil if the predicate needs
// no special handling.
func createTimePredicate(dialectName string, predicate *db.Predicate) (PredicateFN, error) {
	values, isList := predicate.Value.([]any)
	if !isList {
		values = []any{predicate.Value}
	}

	times := make([]any, len(values))
	converted := len(values) > 0
	for i, value := range values {
		times[i] = value
		switch v := value.(type) {
		case time.Time:
			times[i] = v.UTC()
		case string:
			if t, ok := parseTime(v); ok {
				times[i] = t
			} else {
				converted = false
			}
		default:
			converted = false
		}
	}

	if dialectName == dialect.MySQL {
		p := *predicate
		p.Value = times
		if !isList {
			p.Value = times[0]
		}
		return CreateFieldPredicate(&p)
	}

	operator, ok := sqliteTimeOperators[predicate.Operator]
	if dialectName != dialect.SQLite || !ok || !converted {
		return nil, nil
	}

	// The column can have times in several text formats: with or without a "T", a
	// time zone and fractions of a second.
	const normalized = "strftime('%%Y-%%m-%%d %%H:%%M:%%f', %s)"
	argument := fmt.Sprintf(normalized, "?")
	if isList {
		argument = "(" + argument + strings.Repeat(", "+argument, len(times)-1) + ")"
	}

	return func(s *sql.Selector) *sql.Predicate {
		return sql.ExprP(fmt.Sprintf(normalized, s.C(predicate.Field))+" "+operator+" "+argument, times...)
	}, nil
}
