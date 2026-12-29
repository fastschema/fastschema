package schema

import (
	"errors"
	"strings"

	fserrors "github.com/fastschema/fastschema/pkg/errors"
)

// CodeValidationFailed is the code of the error for data that breaks the rules of fields.
const CodeValidationFailed = "VALIDATION_FAILED"

// InvalidField says which rule a value breaks. It does not have the value, which can
// be a secret.
type InvalidField struct {
	Field   string         `json:"field"`
	Rule    string         `json:"rule"`
	Message string         `json:"message"`
	Params  map[string]any `json:"params,omitempty"`
}

// ValidationError has all the broken rules of a mutation.
type ValidationError struct {
	Fields []*InvalidField `json:"fields"`
}

func (e *ValidationError) Error() string {
	messages := make([]string, len(e.Fields))
	for i, field := range e.Fields {
		messages[i] = field.Message
	}

	return strings.Join(messages, "; ")
}

// NewValidationError returns the error for the broken rules, or nil if there are none.
func NewValidationError(fields []*InvalidField) error {
	return newValidationError(fserrors.UnprocessableEntity(), fields)
}

// NewInputError is NewValidationError for values that the type of a field does not have.
func NewInputError(fields []*InvalidField) error {
	return newValidationError(fserrors.BadRequest(), fields)
}

func newValidationError(err *fserrors.Error, fields []*InvalidField) error {
	if len(fields) == 0 {
		return nil
	}

	invalid := &ValidationError{Fields: fields}
	err.Code = CodeValidationFailed

	return err.WithData(invalid).Wrap(invalid)
}

// AsValidationError returns the error for the client if the rules of fields are the
// reason of an error, and nil if not. Callers that give errors another status use it
// to keep this one.
func AsValidationError(err error) *fserrors.Error {
	var statusError *fserrors.Error
	for errors.As(err, &statusError) {
		if statusError.Code == CodeValidationFailed {
			return statusError
		}
		err = statusError.Unwrap()
	}

	return nil
}

// InvalidValue is the error for a value that the type of the field does not have.
func (f *Field) InvalidValue() *InvalidField {
	message := "must be a " + f.Type.String()
	switch f.Type {
	case TypeBool:
		message = "must be true or false"
	case TypeFloat32:
		message = "must be a number from -3.4028235e+38 to 3.4028235e+38"
	case TypeFloat64:
		message = "must be a number from -1.7976931348623157e+308 to 1.7976931348623157e+308"
	case TypeJSON:
		message = "must be valid JSON"
	case TypeUUID:
		message = "must be a UUID, such as 550e8400-e29b-41d4-a716-446655440000"
	case TypeTime:
		message = "must be a time from the year 0 to 9999, such as 2026-01-31T12:00:00Z"
	}

	return f.invalid("type", f.Type.String(), "%s", message)
}

// InvalidAmount is the error for $add with a field that has no sum with a number.
func (f *Field) InvalidAmount() *InvalidField {
	return f.invalid("type", f.Type.String(), "cannot be used with $add, which is for numbers and relations")
}

// InvalidID is the error for a related record whose ID has another type.
func (f *Field) InvalidID() *InvalidField {
	return f.invalid("type", f.Type.String(), "has a record with an invalid ID")
}
