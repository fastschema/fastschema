package versionservice

import (
	"encoding/base64"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

// Values returns the values of the data of a version by the names that the fields have now, and
// the former names of fields that the schema does not have anymore.
func Values(s *schema.Schema, data string) (map[string]any, []string, error) {
	stored, err := decode([]byte(data))
	if err != nil {
		return nil, nil, err
	}

	values, removed, names := make(map[string]any, len(stored)), []string{}, s.VersionFields()
	for key, value := range stored {
		if name, ok := names[key]; ok {
			values[name] = value
			continue
		}
		// It would be confusing if there is a new field with this name.
		if name, _, _ := strings.Cut(key, "#"); !s.HasField(name) {
			removed = append(removed, name)
		}
	}
	slices.Sort(removed)

	return values, slices.Compact(removed), nil
}

// decode returns the values by their keys.
func decode(data []byte) (map[string]any, error) {
	value, err := entity.DecodeJSON(data)
	if err != nil {
		return nil, fmt.Errorf("the data of the version cannot be read: %w", err)
	}
	values, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the data of the version is not an object")
	}

	return values, nil
}

// Value converts a value of a version to the type that the field has now, as a record has it.
// It returns an error if the type has changed and the value does not fit.
func Value(field *schema.Field, stored any) (any, error) {
	if stored == nil {
		return nil, nil
	}

	misfit := fmt.Errorf("a %T is not a value for the field %s", stored, field.Name)
	text, isText := stored.(string)
	switch field.Type {
	case schema.TypeJSON:
		return stored, nil
	case schema.TypeBool:
		if value, ok := stored.(bool); ok {
			return value, nil
		}
		return nil, misfit
	case schema.TypeTime:
		if !isText {
			return nil, misfit
		}
		return time.Parse(time.RFC3339Nano, text)
	case schema.TypeUUID:
		if !isText {
			return nil, misfit
		}
		return uuid.Parse(text)
	case schema.TypeBytes:
		if !isText {
			return nil, misfit
		}
		return base64.StdEncoding.DecodeString(text)
	}

	if !isText {
		number, ok := numberText(stored)
		if !ok {
			return nil, misfit
		}
		text = number
	}

	return schema.StringToFieldValue[any](field, text)
}

// numberText returns a number of JSON without an exponent if it is an integer.
func numberText(value any) (string, bool) {
	switch v := value.(type) {
	case float64:
		if v == math.Trunc(v) && math.Abs(v) < 1<<63 {
			return strconv.FormatFloat(v, 'f', -1, 64), true
		}
		return strconv.FormatFloat(v, 'g', -1, 64), true
	case int64:
		return strconv.FormatInt(v, 10), true
	case uint64:
		return strconv.FormatUint(v, 10), true
	default:
		return "", false
	}
}
