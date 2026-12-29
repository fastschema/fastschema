package schema

import (
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"
)

// maxExactFloat is the limit up to which a float64 holds every integer.
const maxExactFloat = 1 << 53

// IntegerColumn says what the integer columns of a database can hold.
type IntegerColumn struct {
	Max uint64 // largest value of the unsigned types
	// AnyType is true if the column also stores values that are no integers. Records
	// with such a value could not be read again.
	AnyType bool
}

// CheckInteger returns an error if the value is no whole number that the column of an
// integer field can hold. Values of other fields are not checked.
func (f *Field) CheckInteger(column IntegerColumn, value any) *InvalidField {
	if !f.Type.IsInteger() {
		return nil
	}

	number := reflect.ValueOf(plainValue(value))
	switch {
	case number.CanInt():
		return nil
	case number.CanUint():
		return f.checkIntegerRange(column, new(big.Int).SetUint64(number.Uint()))
	case number.CanFloat():
		if x := number.Float(); math.IsInf(x, 0) || x != math.Trunc(x) {
			return f.invalidInteger("must be a whole number")
		}
		whole, _ := big.NewFloat(number.Float()).Int(nil)
		return f.checkIntegerRange(column, whole)
	}

	text, isText := toText(plainValue(value))
	if !isText {
		return nil
	}

	text = strings.TrimSpace(text)
	whole, isNumber := parseWhole(text)
	switch {
	case !isNumber && !column.AnyType:
		return nil // the database refuses it, or knows more formats
	case whole == nil:
		return f.invalidInteger("must be a whole number")
	}

	return f.checkIntegerRange(column, whole)
}

// CheckIntegerJSON returns an error if the number of a JSON document changes when it is
// read for an integer field. Only the text shows this: 1.00000000000000000001 becomes 1.
func (f *Field) CheckIntegerJSON(text string) *InvalidField {
	if !f.Type.IsInteger() || !strings.ContainsAny(text, ".eE") {
		return nil
	}

	whole, _ := parseWhole(text)
	if whole == nil {
		return f.invalidInteger("must be a whole number")
	}
	if !isExactFloat(whole) {
		return f.invalidInteger("must be written without a fraction or an exponent, because its digits would change")
	}

	return nil
}

// ExactInteger returns the integer for a text such as "9007199254740993.0", which some
// databases would read as a float with other digits. Other values are returned as they are.
func ExactInteger(value any) any {
	text, isText := value.(string)
	if !isText || !strings.ContainsAny(text, ".eE") {
		return value
	}
	if whole, _ := parseWhole(strings.TrimSpace(text)); whole != nil && whole.IsInt64() {
		return whole.Int64()
	}

	return value
}

func (f *Field) checkIntegerRange(column IntegerColumn, number *big.Int) *InvalidField {
	limit := uint64(math.MaxInt64)
	if f.Type.IsUnsignedInteger() {
		limit = column.Max
	}
	if number.Cmp(big.NewInt(math.MinInt64)) < 0 || number.Cmp(new(big.Int).SetUint64(limit)) > 0 {
		return f.InvalidRange(column)
	}

	return nil
}

// InvalidRange is the error for a number that is too large for the integer field.
func (f *Field) InvalidRange(column IntegerColumn) *InvalidField {
	limit := uint64(math.MaxInt64)
	if f.Type.IsUnsignedInteger() {
		limit = column.Max
	}

	return f.invalidInteger("must be a whole number from %d to %d", int64(math.MinInt64), limit)
}

func (f *Field) invalidInteger(format string, args ...any) *InvalidField {
	return f.invalid("type", "integer", format, args...)
}

func isExactFloat(number *big.Int) bool {
	if number.IsInt64() && number.Int64() <= maxExactFloat && number.Int64() >= -maxExactFloat {
		return true
	}

	_, accuracy := new(big.Float).SetInt(number).Float64()
	return accuracy == big.Exact
}

// parseWhole returns the exact value of a decimal number, or nil if it has a fraction.
// Numbers with more digits than 64 bits need are cut, so that their size costs nothing.
func parseWhole(text string) (whole *big.Int, isNumber bool) {
	const maxDigits = 25

	if len(text) > maxNumberLength || !decimalNumber.MatchString(text) {
		return nil, false
	}

	mantissa, exponentText, hasExponent := strings.Cut(strings.ToLower(text), "e")
	exponent := 0
	if hasExponent {
		// An exponent that is out of range is cut to the limit of an int.
		exponent, _ = strconv.Atoi(exponentText)
	}
	sign := ""
	if mantissa[0] == '-' || mantissa[0] == '+' {
		sign, mantissa = strings.TrimPrefix(mantissa[:1], "+"), mantissa[1:]
	}
	integer, fraction, _ := strings.Cut(mantissa, ".")

	digits := strings.TrimLeft(integer+fraction, "0")
	if digits == "" {
		return new(big.Int), true
	}
	trimmed := strings.TrimRight(digits, "0")
	// The value is trimmed * 10^zeros.
	zeros := len(digits) - len(trimmed) - len(fraction)
	switch {
	case exponent > maxNumberLength+maxDigits:
		zeros = maxDigits
	case exponent < -2*maxNumberLength:
		return nil, true
	default:
		zeros += exponent
	}
	if zeros < 0 {
		return nil, true
	}
	if len(trimmed)+zeros > maxDigits {
		trimmed, zeros = "1", maxDigits
	}

	whole, isNumber = new(big.Int).SetString(sign+trimmed+strings.Repeat("0", zeros), 10)
	return whole, isNumber
}
