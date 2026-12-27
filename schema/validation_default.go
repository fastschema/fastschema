package schema

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/fastschema/fastschema/pkg/utils"
)

// checkDefault returns an error if the default breaks the rules. The database fills it
// in, so a new record would get it without a check.
func (f *Field) checkDefault(rules *validationRules) *FieldError {
	value, known := f.storedDefault()
	if !known {
		return nil
	}

	broken := []string{}
	for _, invalid := range f.checkItem(rules, value) {
		broken = append(broken, invalid.Message)
	}
	if len(broken) == 0 {
		return nil
	}

	return FieldValidationDefaultInvalid(f.Name, broken)
}

// storedDefault returns the value that the databases store for the default, or false if
// it is not known.
func (f *Field) storedDefault() (any, bool) {
	// The rules are for the value before the setter, but the database does not run the
	// setter. The default can be a hash.
	if f.Default == nil || f.Setter != "" {
		return nil, false
	}

	switch value := f.Default.(type) {
	case string:
		if f.Type.isNumber() {
			return strings.TrimSpace(value), true
		}
		return value, true
	case json.Number:
		return value.String(), true
	case bool:
		if f.Type.isNumber() {
			return utils.If(value, 1, 0), true
		}
	}

	switch v := reflect.ValueOf(f.Default); {
	case v.CanInt(), v.CanUint(), v.CanFloat():
		// The migrations write this text. The databases do not agree on the text for a
		// number with an exponent, so it is no default for a text field.
		text := fmt.Sprint(f.Default)
		return utils.If[any](f.Type.isText() && strings.Contains(text, "e"), f.Default, text), true
	case v.Kind() == reflect.String, v.Kind() == reflect.Map:
		return nil, false // Go code can use SQL expressions.
	}

	return f.Default, true
}
