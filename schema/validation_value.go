package schema

import (
	"database/sql/driver"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// maxNumberLength limits texts with numbers, because exact numbers of any length would
// be slow to read.
const maxNumberLength = 1000

// DecimalNumber returns a text without the spaces that the databases ignore around a number,
// and whether it is a decimal number.
func DecimalNumber(text string) (string, bool) {
	text = strings.Trim(text, " \t\n\v\f\r")
	return text, decimalNumber.MatchString(text)
}

var decimalNumber = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$`)

func (t FieldType) isText() bool {
	return t == TypeString || t == TypeText
}

func (t FieldType) isNumber() bool {
	return t.IsInteger() || t == TypeFloat32 || t == TypeFloat64
}

// CheckValue returns the rules that a new value of the field breaks. Null breaks none.
// The rules of a multiple field apply to each of its values.
func (f *Field) CheckValue(value any) []*InvalidField {
	rules := f.usableRules()
	if rules == nil {
		return nil
	}

	value = plainValue(value)
	list := reflect.ValueOf(value)
	if !f.IsMultiple || value == nil || list.Kind() != reflect.Slice {
		return f.checkItem(rules, value)
	}

	invalid := []*InvalidField{}
	for i := range list.Len() {
		invalid = MergeInvalidFields(invalid, f.checkItem(rules, plainValue(list.Index(i).Interface())))
	}

	return invalid
}

// CheckSum returns the rules that the sum of two values of the field breaks.
func (f *Field) CheckSum(current, added any) []*InvalidField {
	rules := f.usableRules()
	if rules == nil {
		return nil
	}

	amount, ok := f.toNumber(plainValue(added))
	if !ok || !f.Type.isNumber() {
		return []*InvalidField{f.invalidType()}
	}

	// The databases add to null like to zero.
	sum := new(big.Float)
	if current = plainValue(current); current != nil {
		if sum, ok = f.toNumber(current); !ok {
			return []*InvalidField{f.invalidType()}
		}
	}

	switch f.Type {
	case TypeFloat32, TypeFloat64:
		// The stored sum is rounded.
		x, _ := sum.Float64()
		y, _ := amount.Float64()
		var rounded any = x + y
		if f.Type == TypeFloat32 {
			rounded = float32(x + y)
		}
		if sum, ok = f.toNumber(rounded); !ok {
			return []*InvalidField{f.invalidType()}
		}
	default:
		sum = new(big.Float).SetPrec(256).Add(sum, amount)
	}

	return f.checkNumber(rules, sum)
}

// MergeInvalidFields adds the broken rules that are not in the list yet.
func MergeInvalidFields(list, added []*InvalidField) []*InvalidField {
	for _, item := range added {
		known := false
		for _, other := range list {
			known = known || other.Field == item.Field && other.Rule == item.Rule
		}
		if !known {
			list = append(list, item)
		}
	}

	return list
}

// usableRules returns the rules that Init parsed, or nil if the field has none.
func (f *Field) usableRules() *validationRules {
	if f.Validation == nil || f.rules != nil {
		return f.rules
	}

	rules, _ := f.Validation.compile(f)
	return rules
}

func (f *Field) checkItem(rules *validationRules, value any) []*InvalidField {
	switch {
	case value == nil:
		return nil
	case f.Validation.hasNumberRules():
		number, ok := f.toNumber(value)
		if !ok {
			return []*InvalidField{f.invalidType()}
		}
		return f.checkNumber(rules, number)
	case f.Validation.hasTextRules():
		text, ok := toText(value)
		if !ok {
			return []*InvalidField{f.invalidType()}
		}
		return f.checkText(rules, text)
	}

	return nil
}

func (f *Field) checkNumber(rules *validationRules, number *big.Float) []*InvalidField {
	if rules.min != nil && number.Cmp(rules.min) < 0 {
		return []*InvalidField{f.invalid("min", f.Validation.Min, "must be at least %s", f.Validation.Min)}
	}
	if rules.max != nil && number.Cmp(rules.max) > 0 {
		return []*InvalidField{f.invalid("max", f.Validation.Max, "must be at most %s", f.Validation.Max)}
	}

	return nil
}

func (f *Field) checkText(rules *validationRules, text string) (invalid []*InvalidField) {
	v := f.Validation

	// The other rules would only repeat that there is no value.
	if v.NotEmpty && strings.TrimSpace(text) == "" {
		return []*InvalidField{f.invalid("not_empty", true, "must not be empty")}
	}

	length := utf8.RuneCountInString(text)
	if v.MinLength != nil && length < *v.MinLength {
		invalid = append(invalid, f.invalid("min_length", *v.MinLength, "must have at least %s", characters(*v.MinLength)))
	}
	if v.MaxLength != nil && length > *v.MaxLength {
		invalid = append(invalid, f.invalid("max_length", *v.MaxLength, "must have at most %s", characters(*v.MaxLength)))
	}
	if rules.pattern != nil && !rules.pattern.MatchString(text) {
		item := f.invalid("pattern", v.Pattern, "does not have the expected format")
		if v.Message != "" {
			item.Message = v.Message
		}
		invalid = append(invalid, item)
	}

	return invalid
}

func (f *Field) invalid(rule string, param any, format string, args ...any) *InvalidField {
	label := f.Label
	if label == "" {
		label = f.Name
	}

	return &InvalidField{
		Field:   f.Name,
		Rule:    rule,
		Message: label + " " + fmt.Sprintf(format, args...),
		Params:  map[string]any{rule: param},
	}
}

// invalidType is for values that the rules can't check. Some databases would convert
// and store them.
func (f *Field) invalidType() *InvalidField {
	if f.Type.isNumber() {
		return f.invalid("type", "number", "must be a number")
	}

	return f.invalid("type", "text", "must be a text")
}

func characters(count int) string {
	if count == 1 {
		return "1 character"
	}

	return strconv.Itoa(count) + " characters"
}

// plainValue returns the value that the database gets for a pointer or a type such as
// sql.NullString.
func plainValue(value any) any {
	for value != nil {
		v := reflect.ValueOf(value)
		if v.Kind() == reflect.Pointer && v.IsNil() {
			return nil
		}
		if valuer, ok := value.(driver.Valuer); ok {
			if plain, err := valuer.Value(); err == nil {
				return plain
			}
			return value
		}
		if v.Kind() != reflect.Pointer {
			return value
		}
		value = v.Elem().Interface()
	}

	return nil
}

func toText(value any) (string, bool) {
	if data, ok := value.([]byte); ok {
		return string(data), true
	}

	v := reflect.ValueOf(value)
	return v.String(), v.Kind() == reflect.String
}

// toNumber returns the exact value of a number, or of a text with a number.
func (f *Field) toNumber(value any) (*big.Float, bool) {
	switch v := reflect.ValueOf(value); v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return new(big.Float).SetInt64(v.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return new(big.Float).SetUint64(v.Uint()), true
	case reflect.Float32:
		// A float64 column stores the exact value.
		if f.Type != TypeFloat32 {
			return toFloat(v.Float(), true)
		}
		// The float64 of 0.1 is not the one of its float32.
		number, err := strconv.ParseFloat(strconv.FormatFloat(v.Float(), 'g', -1, 32), 64)
		return toFloat(number, err == nil)
	case reflect.Float64:
		return toFloat(v.Float(), true)
	default:
		if text, ok := toText(value); ok {
			return f.parseNumber(text)
		}
		return nil, false
	}
}

func toFloat(number float64, ok bool) (*big.Float, bool) {
	if !ok || math.IsNaN(number) {
		return nil, false
	}

	return new(big.Float).SetFloat64(number), true
}

func (f *Field) parseNumber(text string) (*big.Float, bool) {
	if len(text) > maxNumberLength || !decimalNumber.MatchString(text) {
		return nil, false
	}
	if number, err := strconv.ParseInt(text, 10, 64); err == nil {
		return new(big.Float).SetInt64(number), true
	}
	if number, err := strconv.ParseUint(text, 10, 64); err == nil {
		return new(big.Float).SetUint64(number), true
	}

	number, err := strconv.ParseFloat(text, 64)
	// A float64 does not hold every integer above 2^53, but the databases store them.
	if err == nil && f.Type.IsInteger() && math.Abs(number) >= 1<<53 {
		if exact, ok := new(big.Rat).SetString(text); ok {
			return new(big.Float).SetPrec(256).SetRat(exact), true
		}
	}

	return toFloat(number, err == nil)
}
