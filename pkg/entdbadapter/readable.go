package entdbadapter

import (
	"database/sql/driver"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
	"github.com/ncruces/go-sqlite3"
)

// readable has the types whose columns can store other values than the ones of the type.
// SQLite stores any value in any column, the others convert some values. The functions
// report whether the app can read a value again and write it as JSON. They are also true
// for the values that the database refuses on its own.
var readable = map[schema.FieldType]func(dialectName string, value any) bool{
	schema.TypeBool:    isReadableBool,
	schema.TypeFloat32: func(name string, value any) bool { return isReadableFloat(name, value, 32) },
	schema.TypeFloat64: func(name string, value any) bool { return isReadableFloat(name, value, 64) },
	schema.TypeUUID:    isReadableUUID,
	schema.TypeTime:    isReadableTime,
	schema.TypeJSON:    func(_ string, value any) bool { return isReadableJSON(value) },
}

// isReadable reports whether the app can read a value for a field again. Integers have
// their own check.
func isReadable(dialectName string, field *schema.Field, value any) bool {
	check, ok := readable[field.Type]
	if !ok {
		return true
	}
	if field.Type != schema.TypeJSON {
		stored, err := driver.DefaultParameterConverter.ConvertValue(value)
		if err != nil {
			// The drivers of the other databases know more types. MySQL stores a number that is
			// too large for the converter as the text of a UUID.
			_, isLarge := value.(uint64)
			return dialectName != dialect.SQLite && (!isLarge || field.Type != schema.TypeUUID)
		}
		value = stored
	}
	if data, isBytes := value.([]byte); value == nil || isBytes && data == nil {
		return true // null
	}

	return check(dialectName, value)
}

// isReadableJSON checks only a number in a text, which can be too large for a float. The
// other values of Go have no such numbers.
func isReadableJSON(value any) bool {
	number, isNumber := value.(json.Number)
	_, err := number.Float64()

	return !isNumber || number == "" || err == nil // the empty one is written as 0
}

func isReadableBool(dialectName string, value any) bool {
	number, isNumber := storedNumber(dialectName, value)
	switch dialectName {
	case dialect.SQLite:
		text, isText := toText(value)
		if isText {
			if _, err := strconv.ParseBool(text); err == nil {
				return true
			}
		}
		// A negative zero stays a float, but not the text "-0".
		isInteger := isText && !strings.ContainsAny(text, ".eE")
		return isNumber && (number == 0 && (isInteger || !math.Signbit(number)) || number == 1)
	case dialect.MySQL:
		number = math.Round(number) // the column is an integer
		return !isNumber || number == 0 || number == 1
	}

	return true
}

func isReadableFloat(dialectName string, value any, bits int) bool {
	isSQLite := dialectName == dialect.SQLite
	number, isNumber := storedNumber(dialectName, value)
	if text, isText := toText(value); isText && !isNumber {
		if !isSQLite {
			text = strings.TrimSpace(text)
		}
		if strings.EqualFold(strings.TrimLeft(text, "+-"), "nan") {
			return false
		}
		// This also reads other texts for numbers, such as "Infinity". Numbers that are too
		// large are infinite.
		var err error
		number, err = strconv.ParseFloat(text, 64)
		isNumber = err == nil || math.IsInf(number, 0)
	}
	if !isNumber {
		return !isSQLite
	}
	if bits == 32 {
		number = float64(float32(number))
	}

	return !math.IsInf(number, 0) && !math.IsNaN(number)
}

const sizeUUID = 36 // of the text and of its column in MySQL

func isReadableUUID(dialectName string, value any) bool {
	if dialectName == dialect.Postgres {
		return true
	}
	text, isText := toText(value)
	if data, isBytes := value.([]byte); isBytes && len(data) == len(uuid.UUID{}) {
		return true
	}
	if dialectName != dialect.SQLite {
		// MySQL cuts spaces of any kind after the size of the column, and does not return
		// spaces at the end.
		if len(text) > sizeUUID && strings.Trim(text[sizeUUID:], " \t\n\v\f\r") == "" {
			text = text[:sizeUUID]
		}
		text = strings.TrimRight(text, " ")
	} else if _, isNumber := storedNumber(dialectName, value); isNumber {
		return false // also the digits of some UUIDs without hyphens
	}

	return isText && (text == "" || uuid.Validate(text) == nil)
}

// storedNumber returns the number that a database stores for a value. SQLite does not
// convert bytes.
func storedNumber(dialectName string, value any) (float64, bool) {
	switch v := value.(type) {
	case int64:
		return float64(v), true
	case float64:
		return v, true
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case []byte:
		if dialectName == dialect.SQLite {
			return 0, false
		}
	}

	text, _ := toText(value)
	if text, isNumber := schema.DecimalNumber(text); isNumber {
		number, _ := strconv.ParseFloat(text, 64)
		return number, true
	}

	return 0, false
}

func toText(value any) (string, bool) {
	if data, isBytes := value.([]byte); isBytes {
		return string(data), true
	}
	text, isText := value.(string)

	return text, isText
}

func isReadableTime(dialectName string, value any) bool {
	switch dialectName {
	case dialect.SQLite:
		return isSQLiteTime(value)
	case dialect.Postgres:
		return isPostgresTime(value)
	}

	return true
}

// isSQLiteTime reports whether SQLite reads a value as a time again. Numbers are seconds,
// parts of seconds or days.
func isSQLiteTime(value any) bool {
	if text, isText := value.(string); isText {
		if t, ok := parseTime(text); ok {
			return hasJSONYear(t)
		}
	}
	t, err := sqlite3.TimeFormatAuto.Decode(value)

	return err == nil && hasJSONYear(t.UTC())
}

// postgresDate matches the texts with a year that PostgreSQL reads and Go does not.
var postgresDate = regexp.MustCompile(`^(\d+)-\d{1,2}-\d{1,2}(\D|$)`)

// isPostgresTime is false for the times that are clearly outside of the years of JSON.
// PostgreSQL knows many more formats, and the times are read in the zone of the server.
func isPostgresTime(value any) bool {
	text, _ := toText(value)
	text = strings.TrimSpace(text)
	t, isTime := value.(time.Time)
	// A text without a zone is in the zone of the session, which is not known here.
	for _, layout := range []string{time.RFC3339, time.DateTime + " UTC"} {
		if parsed, err := time.Parse(layout, text); err == nil {
			t, isTime = parsed, true
		}
	}
	if isTime {
		return hasJSONYear(t.Local()) //nolint:gosmopolitan // the driver returns times in this zone
	}
	if strings.EqualFold(strings.TrimLeft(text, "+-"), "infinity") {
		return false
	}
	if date := postgresDate.FindStringSubmatch(text); date != nil {
		year, err := strconv.Atoi(date[1])
		if strings.HasSuffix(strings.ToLower(text), " bc") {
			return err == nil && year <= 1 // the year before 1 is 1 BC
		}
		return err == nil && year <= 9999
	}

	return true
}

// hasJSONYear reports whether a time can be written as JSON.
func hasJSONYear(t time.Time) bool {
	return t.Year() >= 0 && t.Year() <= 9999
}
