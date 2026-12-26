package entity

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/buger/jsonparser"
	"github.com/google/uuid"
)

// maxJSONDepth limits how deep the values of an entity can be nested. Parsing takes
// time for every level, and MySQL does not store deeper JSON values either.
const maxJSONDepth = 100

var errJSONTooDeep = fmt.Errorf("the JSON value has more than %d nested levels", maxJSONDepth)

// MarshalJSON implements the json.Marshaler interface.
func (e *Entity) MarshalJSON() ([]byte, error) {
	return e.appendJSON(nil)
}

// appendJSON writes nested entities to the same buffer. With MarshalJSON, the
// encoder would copy and check them again for every level above them.
func (e *Entity) appendJSON(data []byte) ([]byte, error) {
	if e == nil || e.data == nil {
		return append(data, "null"...), nil
	}

	data = append(data, '{')
	for pair := e.First(); pair != nil; pair = pair.Next() {
		if data[len(data)-1] != '{' {
			data = append(data, ',')
		}

		var err error
		if data, err = appendJSONValue(data, pair.Key); err != nil {
			return nil, err
		}
		data = append(data, ':')
		if data, err = appendJSONValue(data, pair.Value); err != nil {
			return nil, err
		}
	}

	return append(data, '}'), nil
}

func appendJSONValue(data []byte, value any) ([]byte, error) {
	switch v := value.(type) {
	case nil:
		return append(data, "null"...), nil
	case bool:
		return strconv.AppendBool(data, v), nil
	case int:
		return strconv.AppendInt(data, int64(v), 10), nil
	case int64:
		return strconv.AppendInt(data, v, 10), nil
	case uint64:
		return strconv.AppendUint(data, v, 10), nil
	case string:
		if isPlainText(v) {
			data = append(data, '"')
			data = append(data, v...)
			return append(data, '"'), nil
		}
	case uuid.UUID:
		return appendUUID(data, v), nil
	case time.Time:
		// The format of json.Marshal, which reports the times that it does not support.
		if text, err := v.AppendText(append(data, '"')); err == nil {
			return append(text, '"'), nil
		}
	case *Entity:
		return v.appendJSON(data)
	case []*Entity:
		if v == nil {
			return append(data, "null"...), nil
		}

		data = append(data, '[')
		for i, e := range v {
			if i > 0 {
				data = append(data, ',')
			}
			var err error
			if data, err = e.appendJSON(data); err != nil {
				return nil, err
			}
		}
		return append(data, ']'), nil
	}

	encoded, err := json.Marshal(value)
	return append(data, encoded...), err
}

// appendUUID writes the text of uuid.UUID.String without an allocation.
func appendUUID(data []byte, id uuid.UUID) []byte {
	data = append(data, '"')
	for i, part := range [][]byte{id[:4], id[4:6], id[6:8], id[8:10], id[10:]} {
		if i > 0 {
			data = append(data, '-')
		}
		data = hex.AppendEncode(data, part)
	}

	return append(data, '"')
}

// isPlainText reports if the encoder would not escape anything in the text.
func isPlainText(text string) bool {
	for i := range len(text) {
		switch c := text[i]; {
		case c < ' ', c > '~', c == '"', c == '\\', c == '<', c == '>', c == '&':
			return false
		}
	}
	return true
}

// UnmarshalJSON implements the json.Unmarshaler interface.
//
// Objects become entities and arrays of objects become slices of entities. An empty
// array becomes nil, or an empty slice of entities inside of another value. Numbers
// become float64, or int64 and uint64 if they are integers that a float64 cannot hold.
func (e *Entity) UnmarshalJSON(data []byte) (err error) {
	if !validJSONDepth(data) {
		return errJSONTooDeep
	}

	if err := e.unmarshalJSON(data); err != nil {
		return err
	}

	for pair := e.First(); pair != nil; pair = pair.Next() {
		if entities, ok := pair.Value.([]*Entity); ok && len(entities) == 0 {
			pair.Value = nil
		}
	}

	return nil
}

func (e *Entity) unmarshalJSON(data []byte) error {
	return jsonparser.ObjectEach(
		data,
		func(keyData []byte, valueData []byte, dataType jsonparser.ValueType, offset int) error {
			var value any
			var err error

			switch dataType {
			case jsonparser.Object:
				nested := New()
				value, err = nested, nested.unmarshalJSON(valueData)
			case jsonparser.Array:
				value, err = unmarshalJSONArray(string(keyData), valueData)
			default:
				value, err = UnmarshalJSONValue(data, valueData, dataType, offset)
			}
			if err != nil {
				return err
			}

			e.Set(string(keyData), value)
			return nil
		},
	)
}

func unmarshalJSONArray(key string, data []byte) (any, error) {
	entities := []*Entity{}
	values := []any{}

	var itemErr error
	if _, err := jsonparser.ArrayEach(data, func(
		itemData []byte,
		itemType jsonparser.ValueType,
		itemOffset int,
		_ error,
	) {
		if itemErr != nil {
			return
		}

		if itemType == jsonparser.Object {
			item := New()
			itemErr = item.unmarshalJSON(itemData)
			entities = append(entities, item)
			return
		}

		var value any
		value, itemErr = UnmarshalJSONValue(data, itemData, itemType, itemOffset)
		values = append(values, value)
	}); err != nil {
		return nil, err
	}

	if itemErr != nil {
		return nil, itemErr
	}

	if len(entities) > 0 && len(values) > 0 {
		return nil, fmt.Errorf("cannot mix entities and non-entities in a slice: %s=%v", key, string(data))
	}

	if len(values) > 0 {
		return values, nil
	}

	return entities, nil
}

// validJSONDepth reports if the objects and arrays are not nested too deep.
func validJSONDepth(data []byte) bool {
	depth, inString := 0, false
	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case inString && c == '\\':
			i++
		case c == '"':
			inString = !inString
		case inString:
		case c == '{' || c == '[':
			if depth++; depth > maxJSONDepth {
				return false
			}
		case c == '}' || c == ']':
			depth--
		}
	}

	return true
}

// DecodeJSON decodes a JSON value like json.Unmarshal, but integers that a float64
// cannot hold become int64 or uint64.
func DecodeJSON(data []byte) (any, error) {
	var value any
	if !hasLongNumber(data) {
		err := json.Unmarshal(data, &value)
		return value, err
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if decoder.More() {
		return nil, errors.New("invalid data after top-level value")
	}

	return convertJSONNumbers(value)
}

// hasLongNumber reports if there may be an integer that a float64 cannot hold.
func hasLongNumber(data []byte) bool {
	digits := 0
	for _, c := range data {
		if c < '0' || c > '9' {
			digits = 0
			continue
		}
		if digits++; digits > 15 {
			return true
		}
	}

	return false
}

func convertJSONNumbers(value any) (_ any, err error) {
	switch v := value.(type) {
	case json.Number:
		return parseJSONNumber(v.String())
	case []any:
		for i := range v {
			if v[i], err = convertJSONNumbers(v[i]); err != nil {
				return nil, err
			}
		}
	case map[string]any:
		for key := range v {
			if v[key], err = convertJSONNumbers(v[key]); err != nil {
				return nil, err
			}
		}
	}

	return value, nil
}

func parseJSONNumber(number string) (any, error) {
	const maxExact = 1 << 53

	if integer, err := strconv.ParseInt(number, 10, 64); err == nil && (integer > maxExact || integer < -maxExact) {
		return integer, nil
	}
	if integer, err := strconv.ParseUint(number, 10, 64); err == nil && integer > maxExact {
		return integer, nil
	}

	return strconv.ParseFloat(number, 64)
}
