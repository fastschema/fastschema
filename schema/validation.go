package schema

import (
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"

	"github.com/hjson/hjson-go/v4"
)

// maxPatternLength limits the patterns of fields.
const maxPatternLength = 1000

// FieldValidation has the rules for the values of a field. A rule that is not set
// accepts every value.
type FieldValidation struct {
	MinLength *int        `json:"min_length,omitempty"` // number of characters of strings and texts.
	MaxLength *int        `json:"max_length,omitempty"`
	Min       json.Number `json:"min,omitempty"` // a text, because a float64 does not hold every int64 and uint64.
	Max       json.Number `json:"max,omitempty"`
	Pattern   string      `json:"pattern,omitempty"`   // RE2 expression that is searched in strings and texts.
	NotEmpty  bool        `json:"not_empty,omitempty"` // refuses strings and texts with only white space.
	Message   string      `json:"message,omitempty"`   // describes the pattern for people.

	unknown []string // keys of the JSON that are no rules, see compile.
}

var validationKeys = []string{"min_length", "max_length", "min", "max", "pattern", "not_empty", "message"}

// UnmarshalJSON also remembers the keys that are no rules, because a rule with a typo
// would be missing without a hint. The schema reports them with the name of the field.
func (v *FieldValidation) UnmarshalJSON(data []byte) error {
	type validation FieldValidation
	if err := json.Unmarshal(data, (*validation)(v)); err != nil {
		return err
	}

	keys := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &keys); err != nil {
		return err
	}

	v.unknown = nil
	for key := range keys {
		if !slices.Contains(validationKeys, key) {
			v.unknown = append(v.unknown, key)
		}
	}
	slices.Sort(v.unknown)

	return nil
}

// Clone returns a copy of the rules.
func (v *FieldValidation) Clone() *FieldValidation {
	if v == nil {
		return nil
	}

	clone := *v
	clone.MinLength = cloneInt(v.MinLength)
	clone.MaxLength = cloneInt(v.MaxLength)
	clone.unknown = slices.Clone(v.unknown)

	return &clone
}

func cloneInt(value *int) *int {
	if value == nil {
		return nil
	}

	clone := *value
	return &clone
}

func (v *FieldValidation) hasTextRules() bool {
	return v.MinLength != nil || v.MaxLength != nil || v.Pattern != "" || v.NotEmpty
}

func (v *FieldValidation) hasNumberRules() bool {
	return v.Min != "" || v.Max != ""
}

// validationRules are the parsed rules of a field.
type validationRules struct {
	min, max *big.Float
	pattern  *regexp.Regexp
}

// SameRules reports whether the rules of two versions of a field accept the same
// values. Bounds are compared as numbers, because clients can write them differently.
func (f *Field) SameRules(other *Field) bool {
	a, b := f.Validation, other.Validation
	if a == nil {
		a = &FieldValidation{}
	}
	if b == nil {
		b = &FieldValidation{}
	}

	return sameInt(a.MinLength, b.MinLength) && sameInt(a.MaxLength, b.MaxLength) &&
		f.sameBound(a.Min, b.Min) && f.sameBound(a.Max, b.Max) &&
		a.Pattern == b.Pattern && a.NotEmpty == b.NotEmpty && a.Message == b.Message
}

func sameInt(a, b *int) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func (f *Field) sameBound(a, b json.Number) bool {
	if a == b {
		return true
	}

	x, isNumber := f.parseBound(a)
	y, isOtherNumber := f.parseBound(b)
	return isNumber && isOtherNumber && x.Cmp(y) == 0
}

// compile parses the rules. The rules are not usable if there are errors.
func (v *FieldValidation) compile(field *Field) (*validationRules, []*FieldError) {
	rules, errs := &validationRules{}, []*FieldError{}
	for _, key := range v.unknown {
		errs = append(errs, FieldValidationRuleUnknown(field.Name, key))
	}
	if v.hasTextRules() && !field.Type.isText() {
		errs = append(errs, FieldValidationTypeMismatch(field, "min_length, max_length, pattern and not_empty", "string and text"))
	}
	if v.hasNumberRules() && !field.Type.isNumber() {
		errs = append(errs, FieldValidationTypeMismatch(field, "min and max", "number"))
	}

	if v.MinLength != nil && *v.MinLength < 0 {
		errs = append(errs, FieldValidationLengthInvalid(field.Name, "min_length"))
	}
	if v.MaxLength != nil && *v.MaxLength < 0 {
		errs = append(errs, FieldValidationLengthInvalid(field.Name, "max_length"))
	}
	if v.MinLength != nil && v.MaxLength != nil && *v.MinLength > *v.MaxLength {
		errs = append(errs, FieldValidationRangeInvalid(field.Name, "min_length", "max_length"))
	}

	var ok bool
	if v.Min != "" {
		if rules.min, ok = field.parseBound(v.Min); !ok {
			errs = append(errs, FieldValidationNumberInvalid(field.Name, "min"))
		}
	}
	if v.Max != "" {
		if rules.max, ok = field.parseBound(v.Max); !ok {
			errs = append(errs, FieldValidationNumberInvalid(field.Name, "max"))
		}
	}
	if rules.min != nil && rules.max != nil && rules.min.Cmp(rules.max) > 0 {
		errs = append(errs, FieldValidationRangeInvalid(field.Name, "min", "max"))
	}

	if len(v.Pattern) > maxPatternLength {
		errs = append(errs, FieldValidationPatternInvalid(field.Name, fmt.Errorf("it is longer than %d bytes", maxPatternLength)))
	} else if v.Pattern != "" {
		var err error
		if rules.pattern, err = regexp.Compile(v.Pattern); err != nil {
			errs = append(errs, FieldValidationPatternInvalid(field.Name, err))
		}
	}

	return rules, errs
}

// parseBound also refuses numbers that JSON does not have, because schemas are saved
// as JSON.
func (f *Field) parseBound(bound json.Number) (*big.Float, bool) {
	if !json.Valid([]byte(bound)) {
		return nil, false
	}

	return f.parseNumber(bound.String())
}

// ValidateRules returns *SchemaErrors with the mistakes in the rules of the fields.
func (s *Schema) ValidateRules() error {
	errs := &SchemaErrors{Schema: s.Name}
	for _, field := range s.Fields {
		errs.FieldErrors = append(errs.FieldErrors, field.validateRules()...)
	}
	if errs.HasErrors() {
		return errs
	}

	return nil
}

// parseValidationTag decodes the rules of a struct tag. HJSON would read the bounds as
// texts that end with the line, and other numbers as float64.
func parseValidationTag(tag string) (*FieldValidation, error) {
	options := hjson.DefaultDecoderOptions()
	options.UseJSONNumber = true

	var rules any
	if err := hjson.UnmarshalWithOptions([]byte(tag), &rules, options); err != nil {
		return nil, err
	}

	data, err := json.Marshal(rules)
	if err != nil {
		return nil, err
	}

	validation := &FieldValidation{}
	return validation, json.Unmarshal(data, validation)
}

// validateRules returns the mistakes in the rules of the field, and a default that
// breaks them.
func (f *Field) validateRules() []*FieldError {
	if f.Validation == nil {
		return nil
	}

	rules, errs := f.Validation.compile(f)
	if len(errs) == 0 {
		if err := f.checkDefault(rules); err != nil {
			errs = append(errs, err)
		}
	}

	return errs
}
