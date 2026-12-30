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

// Problem names a column with values that a database cannot store.
type Problem struct {
	Table  string `json:"table"`
	Column string `json:"column"`
	Reason string `json:"reason"` // for the first of the values
	Rows   int64  `json:"rows"`
}

func (p Problem) String() string {
	return fmt.Sprintf("the column %s of the table %s %s (rows: %d)", p.Column, p.Table, p.Reason, p.Rows)
}

type problems struct {
	list []Problem
	at   map[[2]string]int // by table and column
}

func (p *problems) add(table, column, reason string) {
	key := [2]string{table, column}
	if at, ok := p.at[key]; ok {
		p.list[at].Rows++
		return
	}
	if p.at == nil {
		p.at = map[[2]string]int{}
	}
	p.at[key] = len(p.list)
	p.list = append(p.list, Problem{Table: table, Column: column, Reason: reason, Rows: 1})
}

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
		if dialectName == dialect.MySQL && v.Year() < 1 {
			return "has a time in the year 0, which cannot be written to MySQL"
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
		if dialectName != dialect.SQLite {
			return checkJSON(dialectName, text)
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

// maxMySQLDepth is how deep a JSON document can be. MariaDB only stores 31 levels, but it
// has the same dialect.
const maxMySQLDepth = 100

// checkJSON returns what a database does not store of a valid document. It is not complete:
// MySQL also refuses numbers that are too large for a float.
func checkJSON(dialectName, text string) string {
	escape := func(i int) (code uint64, ok bool) {
		if i+6 > len(text) || text[i] != '\\' || text[i+1] != 'u' {
			return 0, false
		}
		code, _ = strconv.ParseUint(text[i+2:i+6], 16, 32)
		return code, true
	}
	depth, inText := 0, false
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '"':
			inText = !inText
		case '[', '{':
			if inText {
				continue
			}
			if depth++; dialectName == dialect.MySQL && depth > maxMySQLDepth {
				return fmt.Sprintf("has JSON with more than %d levels, which MySQL does not store", maxMySQLDepth)
			}
		case ']', '}':
			if !inText {
				depth--
			}
		case '\\':
			code, isEscape := escape(i)
			if !isEscape {
				i++ // such as \" or \\
				continue
			}
			if code == 0 && dialectName == dialect.Postgres {
				return `has JSON with the character \u0000, which PostgreSQL does not store`
			}
			if code >= 0xd800 && code <= 0xdfff {
				next, _ := escape(i + 6)
				if code >= 0xdc00 || next < 0xdc00 || next > 0xdfff {
					return "has JSON with half of a character, which only SQLite stores"
				}
				i += 6
			}
			i += 5
		}
	}

	return ""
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
