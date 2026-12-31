package schema

import (
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// maxExactFloat is the limit up to which a float64 holds every integer.
const maxExactFloat = 1 << 53

// IntegerColumn says what the column of an integer field can hold.
type IntegerColumn struct {
	Min int64
	Max uint64
	// Limit is the largest value that CheckInteger accepts. It can be more than Max,
	// because the databases refuse values for small columns on their own.
	Limit uint64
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

	plain := plainValue(value)
	if column.AnyType && !isStoredInteger(plain) {
		return f.invalidInteger("must be a whole number")
	}
	text, isText := toText(plain)
	if !isText {
		return nil
	}

	text, _ = DecimalNumber(text)
	whole, isNumber := parseWhole(text)
	switch {
	case !isNumber && !column.AnyType:
		return nil // the database refuses it, or knows more formats
	case whole == nil:
		return f.invalidInteger("must be a whole number")
	}

	return f.checkIntegerRange(column, whole)
}

// isStoredInteger is false for the values that SQLite does not convert to an integer.
func isStoredInteger(value any) bool {
	if _, isTime := value.(time.Time); isTime {
		return false
	}
	v := reflect.ValueOf(value)
	if v.Kind() != reflect.Slice || v.Type().Elem().Kind() != reflect.Uint8 {
		return true
	}
	_, err := strconv.ParseInt(string(v.Bytes()), 10, 64)

	return err == nil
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
	text, _ = DecimalNumber(text)
	if whole, _ := parseWhole(text); whole != nil && whole.IsInt64() {
		return whole.Int64()
	}

	return value
}

func (f *Field) checkIntegerRange(column IntegerColumn, number *big.Int) *InvalidField {
	if number.Cmp(big.NewInt(math.MinInt64)) < 0 || number.Cmp(new(big.Int).SetUint64(column.Limit)) > 0 {
		return f.InvalidRange(column)
	}

	return nil
}

// InvalidRange is the error for a number that is too large for the integer field.
func (f *Field) InvalidRange(column IntegerColumn) *InvalidField {
	return f.invalidInteger("must be a whole number from %d to %d", column.Min, column.Max)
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
