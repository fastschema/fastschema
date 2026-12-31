package backup

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"
	"unicode/utf8"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

// The values of a row are JSON values: numbers, booleans, null and texts. Times are written
// as RFC 3339 in UTC, bytes in base64 and JSON documents as a text, so that NULL is not the
// same as the document null.
//
// SQLite stores any value in any column, and the other databases have values that the types
// of the fields do not have, such as the time "infinity". These are kept as an object that
// names how the database stores them. Only the same kind of database can restore them.

// special is a value that does not fit to the type of its field.
type special struct {
	Int    *string `json:"int,omitempty"`
	Float  *string `json:"float,omitempty"`
	Text   *string `json:"text,omitempty"`
	Base64 *string `json:"base64,omitempty"`
	// RawText is a text in base64, because it is not UTF-8.
	RawText *string `json:"raw_text,omitempty"`
}

// appendJSON adds a text or a special value, which always have a JSON.
func appendJSON(line []byte, value any) []byte {
	text := &bytes.Buffer{}
	encoder := json.NewEncoder(text)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value) //nolint:errchkjson // Only texts and special values come here.

	return append(line, bytes.TrimSuffix(text.Bytes(), []byte("\n"))...)
}

// textOf converts bytes that are a text. The driver of MySQL returns texts as bytes. For
// SQLite, these are different values, but the app stores JSON as bytes there.
func textOf(dialectName string, fieldType schema.FieldType, value any) any {
	if data, isBytes := value.([]byte); isBytes && fieldType != schema.TypeBytes &&
		(dialectName != dialect.SQLite || fieldType == schema.TypeJSON) {
		return string(data)
	}

	return value
}

// appendValue adds a value, as the driver of the database has returned it, to a line. It
// has no error: whatever is in the database, it must not stop all backups.
func appendValue(line []byte, dialectName string, fieldType schema.FieldType, stored any) []byte {
	if stored == nil {
		return append(line, "null"...)
	}

	value := textOf(dialectName, fieldType, stored)
	switch {
	case fieldType == schema.TypeBool:
		switch v := value.(type) {
		case bool:
			return strconv.AppendBool(line, v)
		case int64:
			if v == 0 || v == 1 {
				return strconv.AppendBool(line, v == 1)
			}
		}

	case fieldType.IsInteger():
		switch v := value.(type) {
		case int64:
			return strconv.AppendInt(line, v, 10)
		case uint64:
			return strconv.AppendUint(line, v, 10)
		case string: // large unsigned numbers of MySQL
			if number, err := strconv.ParseUint(v, 10, 64); err == nil && dialectName == dialect.MySQL {
				return strconv.AppendUint(line, number, 10)
			}
		}

	case fieldType == schema.TypeFloat32, fieldType == schema.TypeFloat64:
		if number, bits, ok := toFloat(fieldType, value); ok && !math.IsNaN(number) && !math.IsInf(number, 0) {
			return strconv.AppendFloat(line, number, 'g', -1, bits)
		}

	case fieldType == schema.TypeTime:
		if v, ok := value.(time.Time); ok && v.UTC().Year() >= 0 && v.UTC().Year() <= 9999 {
			return append(append(append(line, '"'), v.UTC().Format(time.RFC3339Nano)...), '"')
		}

	case fieldType == schema.TypeUUID:
		if text, ok := value.(string); ok && len(text) == 36 {
			if id, err := uuid.Parse(text); err == nil {
				return append(append(append(line, '"'), id.String()...), '"')
			}
		}

	case fieldType == schema.TypeBytes:
		if data, ok := value.([]byte); ok {
			return appendJSON(line, base64.StdEncoding.EncodeToString(data))
		}

	default: // texts and JSON
		text, ok := value.(string)
		if ok && utf8.ValidString(text) && (fieldType != schema.TypeJSON || json.Valid([]byte(text))) {
			return appendJSON(line, text)
		}
	}

	if dialectName == dialect.SQLite {
		value = stored
	}

	return appendSpecial(line, value)
}

func toFloat(fieldType schema.FieldType, value any) (number float64, bits int, ok bool) {
	switch v := value.(type) {
	case float32:
		return float64(v), 32, true
	case float64:
		// The shortest text is the same number again if it is read for a float32.
		if fieldType == schema.TypeFloat32 && float64(float32(v)) == v {
			return v, 32, true
		}
		return v, 64, true
	}

	return 0, 0, false
}

func appendSpecial(line []byte, value any) []byte {
	text, stored := "", special{}
	switch v := value.(type) {
	case int64:
		text, stored.Int = strconv.FormatInt(v, 10), &text
	case uint64:
		text, stored.Int = strconv.FormatUint(v, 10), &text
	case bool:
		text, stored.Int = strconv.Itoa(map[bool]int{true: 1}[v]), &text
	case float32:
		text, stored.Float = strconv.FormatFloat(float64(v), 'g', -1, 32), &text
	case float64:
		text, stored.Float = strconv.FormatFloat(v, 'g', -1, 64), &text
	case time.Time:
		if v.Year() != 9999 { // SQLite could not read the year 10000 of UTC.
			v = v.UTC()
		}
		text, stored.Text = longTime(v), &text
	case []byte:
		text, stored.Base64 = base64.StdEncoding.EncodeToString(v), &text
	case string:
		if text, stored.Text = v, &text; !utf8.ValidString(v) {
			text, stored.Text, stored.RawText = base64.StdEncoding.EncodeToString([]byte(v)), nil, &text
		}
	default:
		text, stored.Text = fmt.Sprint(v), &text
	}

	return appendJSON(line, stored)
}

// longTime also writes the years that RFC 3339 does not have, as PostgreSQL does.
func longTime(t time.Time) string {
	year, suffix := t.Year(), ""
	if year <= 0 {
		year, suffix = 1-year, " BC"
	}

	return fmt.Sprintf("%04d-%s%s", year, t.Format("01-02 15:04:05.999999999Z07:00"), suffix)
}

func parseInteger(text string) (any, error) {
	if number, err := strconv.ParseInt(text, 10, 64); err == nil {
		return number, nil
	}

	return strconv.ParseUint(text, 10, 64)
}

var errValue = errors.New("the value does not fit to the type of the column")

// parseValue returns the value for a statement.
func parseValue(fieldType schema.FieldType, content json.RawMessage) (value any, isSpecial bool, err error) {
	if string(content) == "null" {
		return nil, false, nil
	}
	if len(content) > 0 && content[0] == '{' {
		value, err = parseSpecial(content)
		return value, true, err
	}

	switch {
	case fieldType == schema.TypeBool:
		if text := string(content); text == "true" || text == "false" {
			return text == "true", false, nil
		}
		return nil, false, errValue

	case fieldType.IsInteger():
		if number, err := parseInteger(string(content)); err == nil {
			return number, false, nil
		}
		return nil, false, errValue

	case fieldType == schema.TypeFloat32, fieldType == schema.TypeFloat64:
		if number, err := strconv.ParseFloat(string(content), 64); err == nil {
			return number, false, nil
		}
		return nil, false, errValue
	}

	var text string
	if err := json.Unmarshal(content, &text); err != nil {
		return nil, false, errValue
	}
	switch fieldType {
	case schema.TypeTime:
		value, err = time.Parse(time.RFC3339Nano, text)
	case schema.TypeUUID:
		if len(text) != 36 {
			return nil, false, errValue
		}
		_, err = uuid.Parse(text)
		value = text
	case schema.TypeBytes:
		value, err = base64.StdEncoding.DecodeString(text)
	case schema.TypeJSON:
		if value = text; !json.Valid([]byte(text)) {
			err = errValue
		}
	default:
		value = text
	}
	if err != nil {
		return nil, false, errValue
	}

	return value, false, nil
}

func parseSpecial(content json.RawMessage) (value any, err error) {
	stored := special{}
	if err := json.Unmarshal(content, &stored); err != nil {
		return nil, errValue
	}
	switch {
	case stored.Int != nil:
		value, err = parseInteger(*stored.Int)
	case stored.Float != nil:
		value, err = strconv.ParseFloat(*stored.Float, 64)
	case stored.Text != nil:
		value = *stored.Text
	case stored.Base64 != nil:
		value, err = base64.StdEncoding.DecodeString(*stored.Base64)
	case stored.RawText != nil:
		var text []byte
		text, err = base64.StdEncoding.DecodeString(*stored.RawText)
		value = string(text)
	default:
		err = errValue
	}
	if err != nil {
		return nil, errValue
	}

	return value, nil
}
