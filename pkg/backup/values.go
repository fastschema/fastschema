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
}

func appendJSON(line []byte, value any) ([]byte, error) {
	text := &bytes.Buffer{}
	encoder := json.NewEncoder(text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}

	return append(line, bytes.TrimSuffix(text.Bytes(), []byte("\n"))...), nil
}

// appendValue adds a value, as the driver of the database has returned it, to a line.
func appendValue(line []byte, dialectName string, fieldType schema.FieldType, value any) ([]byte, error) {
	if value == nil {
		return append(line, "null"...), nil
	}
	// The driver of MySQL returns texts as bytes. For SQLite, these are different values, but
	// the app stores JSON as bytes there.
	if data, isBytes := value.([]byte); isBytes && fieldType != schema.TypeBytes &&
		(dialectName != dialect.SQLite || fieldType == schema.TypeJSON) {
		value = string(data)
	}

	switch {
	case fieldType == schema.TypeBool:
		switch v := value.(type) {
		case bool:
			return strconv.AppendBool(line, v), nil
		case int64:
			if v == 0 || v == 1 {
				return strconv.AppendBool(line, v == 1), nil
			}
		}

	case fieldType.IsInteger():
		switch v := value.(type) {
		case int64:
			return strconv.AppendInt(line, v, 10), nil
		case uint64:
			return strconv.AppendUint(line, v, 10), nil
		case string: // large unsigned numbers of MySQL
			if number, err := strconv.ParseUint(v, 10, 64); err == nil && dialectName == dialect.MySQL {
				return strconv.AppendUint(line, number, 10), nil
			}
		}

	case fieldType == schema.TypeFloat32, fieldType == schema.TypeFloat64:
		if number, bits, ok := toFloat(fieldType, value); ok && !math.IsNaN(number) && !math.IsInf(number, 0) {
			return strconv.AppendFloat(line, number, 'g', -1, bits), nil
		}

	case fieldType == schema.TypeTime:
		if v, ok := value.(time.Time); ok {
			v = v.UTC()
			if v.Year() < 0 || v.Year() > 9999 {
				return nil, fmt.Errorf("the year %d cannot be written", v.Year())
			}
			return append(append(append(line, '"'), v.Format(time.RFC3339Nano)...), '"'), nil
		}

	case fieldType == schema.TypeUUID:
		if text, ok := value.(string); ok && len(text) == 36 {
			if id, err := uuid.Parse(text); err == nil {
				return append(append(append(line, '"'), id.String()...), '"'), nil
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

func appendSpecial(line []byte, value any) ([]byte, error) {
	text, stored := "", special{}
	switch v := value.(type) {
	case int64:
		text, stored.Int = strconv.FormatInt(v, 10), &text
	case bool:
		text, stored.Int = strconv.Itoa(map[bool]int{true: 1}[v]), &text
	case float32:
		text, stored.Float = strconv.FormatFloat(float64(v), 'g', -1, 32), &text
	case float64:
		text, stored.Float = strconv.FormatFloat(v, 'g', -1, 64), &text
	case time.Time:
		text, stored.Text = v.UTC().Format(time.RFC3339Nano), &text
	case []byte:
		text, stored.Base64 = base64.StdEncoding.EncodeToString(v), &text
	case string:
		if utf8.ValidString(v) {
			text, stored.Text = v, &text
		} else if stored.Base64 = &text; true {
			text = base64.StdEncoding.EncodeToString([]byte(v))
		}
	default:
		return nil, fmt.Errorf("a value has the unknown type %T", value)
	}

	return appendJSON(line, stored)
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
		if number, err := strconv.ParseInt(string(content), 10, 64); err == nil {
			return number, false, nil
		}
		if number, err := strconv.ParseUint(string(content), 10, 64); err == nil {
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
		value, err = strconv.ParseInt(*stored.Int, 10, 64)
	case stored.Float != nil:
		value, err = strconv.ParseFloat(*stored.Float, 64)
	case stored.Text != nil:
		value = *stored.Text
	case stored.Base64 != nil:
		value, err = base64.StdEncoding.DecodeString(*stored.Base64)
	default:
		err = errValue
	}
	if err != nil {
		return nil, errValue
	}

	return value, nil
}
