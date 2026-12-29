package contentservice

import (
	"slices"

	"github.com/buger/jsonparser"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
)

// checkIntegers refuses numbers for integer fields that would change when the body is
// read. The body is read again because its entity already has the changed numbers.
func checkIntegers(c fs.Context, s *schema.Schema) error {
	if !slices.ContainsFunc(s.Fields, func(f *schema.Field) bool { return f.Type.IsInteger() }) {
		return nil
	}

	body, err := c.Body()
	if err != nil {
		return errors.BadRequest(err.Error())
	}

	var invalid []*schema.InvalidField
	check := func(name, value []byte, dataType jsonparser.ValueType) {
		if field := s.Field(string(name)); field != nil && dataType == jsonparser.Number {
			if item := field.CheckIntegerJSON(string(value)); item != nil {
				invalid = schema.MergeInvalidFields(invalid, []*schema.InvalidField{item})
			}
		}
	}

	if err := jsonparser.ObjectEach(body, func(key, value []byte, dataType jsonparser.ValueType, _ int) error {
		if name := string(key); (name != "$set" && name != "$add") || dataType != jsonparser.Object {
			check(key, value, dataType)
			return nil
		}

		return jsonparser.ObjectEach(value, func(key, value []byte, dataType jsonparser.ValueType, _ int) error {
			check(key, value, dataType)
			return nil
		})
	}); err != nil {
		return errors.BadRequest(err.Error())
	}

	return schema.NewInputError(invalid)
}
