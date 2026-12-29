package entdbadapter

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/schema"
)

// sqlDate matches a date without quotes, which SQL reads as a subtraction.
var sqlDate = regexp.MustCompile(`^\d+-\d+-\d+$`)

// InvalidDefaults returns the errors for the defaults that the database stores in a new
// record, but that the app cannot read again as the type of the field.
func InvalidDefaults(dialectName string, s *schema.Schema) (errs []*schema.FieldError) {
	for _, field := range s.Fields {
		if invalid := checkDefault(dialectName, field); invalid != nil {
			errs = append(errs, schema.FieldDefaultInvalid(field.Name, invalid.Message))
		}
	}

	return errs
}

func checkDefault(dialectName string, field *schema.Field) *schema.InvalidField {
	value := field.Default
	text, isText := value.(string)
	if _, isBool := value.(bool); !isText && !isBool {
		number := reflect.ValueOf(value)
		if !number.CanInt() && !number.CanUint() && !number.CanFloat() {
			return nil // no default, or an SQL expression of Go code
		}
	}

	switch {
	case field.Type.IsInteger():
		if _, isBool := value.(bool); isBool || dialectName != dialect.SQLite {
			return nil // a boolean is stored as 0 or 1, and the others round a fraction
		}
		return field.CheckInteger(integerColumn(dialectName, field.Type), value)
	case field.Type == schema.TypeJSON:
		if dialectName != dialect.SQLite || text == "" || json.Valid([]byte(text)) {
			return nil
		}
		return field.InvalidValue()
	case isText && (field.Type == schema.TypeTime || field.Type == schema.TypeUUID):
		// The migrations write this text as SQL, without quotes.
		var isLiteral bool
		if value, isLiteral = sqlLiteral(dialectName, text); !isLiteral {
			return nil
		}
	}
	if isReadable(dialectName, field, value) {
		return nil
	}

	return field.InvalidValue()
}

// sqlLiteral returns the value of a default that is written as SQL. It is false for
// expressions, keywords and what the database refuses.
func sqlLiteral(dialectName, text string) (string, bool) {
	text = strings.TrimSpace(text)
	isExpression := strings.Contains(text, "(")
	if dialectName == dialect.MySQL {
		isExpression = strings.HasPrefix(text, "(") // the migrations quote the others
	}
	if isExpression {
		return "", false
	}
	if len(text) > 1 && text[0] == '\'' && text[len(text)-1] == '\'' {
		return text[1 : len(text)-1], true
	}

	switch {
	case dialectName == dialect.MySQL:
		return text, true
	case dialectName == dialect.SQLite && sqlDate.MatchString(text):
		return "0", true // a small number, which is no time and no UUID
	}

	_, isNumber := schema.DecimalNumber(text)

	return text, dialectName == dialect.SQLite && isNumber
}
