package backup

import (
	"fmt"
	"math"
	"strconv"
	"time"
	"unicode/utf8"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
)

// checkValue returns why the column of a field cannot hold a value, or an empty string. The
// databases would refuse most of these values, but only after others were written.
func checkValue(dialectName string, field *schema.Field, value any) string {
	switch v := value.(type) {
	case nil:
		if !field.Optional {
			return "is empty, but the field is required"
		}
	case int64:
		if column := entdbadapter.IntegerRange(dialectName, field.Type); v < column.Min || v > 0 && uint64(v) > column.Max {
			return fmt.Sprintf("has a number that is too large for the type %s", field.Type)
		}
	case uint64:
		if v > entdbadapter.IntegerRange(dialectName, field.Type).Max {
			return fmt.Sprintf("has a number that is too large for the type %s", field.Type)
		}
	case time.Time:
		if dialectName == dialect.MySQL && v.IsZero() {
			return "has the time 0001-01-01, which MySQL does not store"
		}
	case []byte:
		if limit := maxBytes(field.Size); dialectName == dialect.MySQL && int64(len(v)) > limit {
			return fmt.Sprintf("has %d bytes, but the column can only have %d", len(v), limit)
		}
	case string:
		return checkText(dialectName, field, v)
	}

	return ""
}

func checkText(dialectName string, field *schema.Field, text string) string {
	switch {
	case field.Type == schema.TypeJSON:
		if dialectName == dialect.Postgres && !isPostgresJSON(text) {
			return `has JSON with the character \u0000 or half of a character, which PostgreSQL does not store`
		}
	case dialectName == dialect.Postgres:
		for i := range len(text) {
			if text[i] == 0 {
				return "has a text with the character 0, which PostgreSQL does not store"
			}
		}
	case dialectName != dialect.MySQL || field.Type == schema.TypeUUID:
	case field.Type == schema.TypeEnum && len(field.Enums) > 0:
		for _, enum := range field.Enums {
			if enum.Value == text {
				return ""
			}
		}
		return fmt.Sprintf("has the text %q, which is not one of the values of the field", shortText(text))
	default:
		if limit := maxCharacters(field); limit > 0 && int64(utf8.RuneCountInString(text)) > limit {
			return fmt.Sprintf("has a text with %d characters, but the column can only have %d", utf8.RuneCountInString(text), limit)
		}
	}

	return ""
}

func shortText(text string) string {
	if runes := []rune(text); len(runes) > 50 {
		return string(runes[:50]) + "..."
	}

	return text
}

// maxBytes returns the size of the type that MySQL gets for a field with bytes.
func maxBytes(size int64) int64 {
	switch {
	case size > 0 && size <= math.MaxUint8:
		return math.MaxUint8
	case size <= math.MaxUint16:
		return math.MaxUint16
	case size < 1<<24:
		return 1<<24 - 1
	default:
		return math.MaxUint32
	}
}

// maxCharacters returns the size of the type that MySQL gets for a text, 0 for no limit
// that matters.
func maxCharacters(field *schema.Field) int64 {
	switch {
	case field.Type == schema.TypeText && field.Size <= 0, field.Size > math.MaxUint16:
		return 0
	case field.Size <= 0:
		return 255
	default:
		return field.Size
	}
}

// isPostgresJSON is false for escapes that are no character.
func isPostgresJSON(text string) bool {
	escape := func(i int) uint64 {
		if i+6 > len(text) || text[i] != '\\' || text[i+1] != 'u' {
			return 0
		}
		code, _ := strconv.ParseUint(text[i+2:i+6], 16, 32)
		return code
	}
	for i := 0; i < len(text); i++ {
		if text[i] != '\\' {
			continue
		}
		if i+1 < len(text) && text[i+1] != 'u' {
			i++
			continue
		}
		switch code := escape(i); {
		case code == 0 || code >= 0xdc00 && code <= 0xdfff:
			return false
		case code >= 0xd800 && code <= 0xdbff:
			if next := escape(i + 6); next < 0xdc00 || next > 0xdfff {
				return false
			}
			i += 6
		}
		i += 5
	}

	return true
}

// storedTime returns the time that the column can have, which can have less digits for the
// fraction of a second. By themselves, MySQL would round it and MariaDB would cut it.
func storedTime(dialectName string, t time.Time) time.Time {
	switch dialectName {
	case dialect.MySQL:
		return t.Truncate(time.Second)
	case dialect.Postgres:
		return t.Truncate(time.Microsecond)
	}

	return t
}

// maxMySQLName is in characters. PostgreSQL cuts long names, the service of the schemas
// checks what that means.
const maxMySQLName = 64

func checkNames(dialectName string, tables []*entdbadapter.StoredTable) error {
	if dialectName != dialect.MySQL {
		return nil
	}
	for _, table := range tables {
		names := []string{table.Name}
		for _, field := range table.Fields {
			names = append(names, field.Name)
		}
		for _, name := range names {
			if utf8.RuneCountInString(name) > maxMySQLName {
				return fmt.Errorf("the name %s in the table %s is too long for MySQL, which allows %d characters", name, table.Name, maxMySQLName)
			}
		}
	}

	return nil
}
