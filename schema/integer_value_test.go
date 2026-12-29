package schema

import (
	"database/sql"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCheckInteger(t *testing.T) {
	mysql := IntegerColumn{Min: math.MinInt64, Max: math.MaxInt64, Limit: math.MaxInt64}
	mysqlUnsigned := IntegerColumn{Max: math.MaxUint64, Limit: math.MaxUint64}
	mysqlSmall := IntegerColumn{Min: math.MinInt8, Max: math.MaxInt8, Limit: math.MaxInt64}
	sqlite := IntegerColumn{Min: math.MinInt64, Max: math.MaxInt64, Limit: math.MaxInt64, AnyType: true}
	number := 1.5
	const (
		whole  = "Count must be a whole number"
		signed = whole + " from -9223372036854775808 to 9223372036854775807"
	)
	for _, test := range []struct {
		column    IntegerColumn
		fieldType FieldType
		values    []any
		want      string
	}{
		{mysql, TypeInt64, []any{
			nil, 5, int8(-5), uint8(5), 2.0, float32(2), -0.0, 1e18, "5", "2.0", "2.", "+5", "1e3", " 12 ", "1200e-2", "0.0e-5000",
			"9007199254740993.0", true, []byte("7"), sql.NullFloat64{}, (*float64)(nil), "abc", "", "0x10",
		}, ""},
		{sqlite, TypeInt64, []any{nil, 5, 2.0, 1e18, "5", "2.0", " 12 ", "1e3", "9007199254740993", "9007199254740993.0", true}, ""},
		{mysqlUnsigned, TypeUint64, []any{uint64(math.MaxUint64), 1.8e19, "18446744073709551615", -5}, ""},
		{mysql, TypeFloat64, []any{1.5, "1.5", math.Inf(1)}, ""},
		{mysql, TypeString, []any{"1.5"}, ""},
		{mysql, TypeInt8, []any{
			1.5, -0.5, float32(1.5), 1e-300, math.NaN(), math.Inf(1), math.Inf(-1), "1.5", ".5", "5e-1", " 1.5 ", "1e-99999999999999999999",
			"1.00000000000000000001", "9007199254740993.5", []byte("1.5"), &number, sql.NullFloat64{Float64: 1.5, Valid: true},
		}, whole},
		{sqlite, TypeUint32, []any{1.5, "1.5", "abc", "", "0x10", "1_000", strings.Repeat("1", 1001)}, whole},
		{mysql, TypeInt64, []any{
			uint64(math.MaxUint64), 1e19, 1e300, -1e19, "9223372036854775808", "-9223372036854775809", "1e300", "1e99999999999999999999",
			strings.Repeat("9", 1000), "1" + strings.Repeat("0", 500) + "e400",
		}, signed},
		{sqlite, TypeUint64, []any{uint64(math.MaxUint64), 1.8e19, "9223372036854775808"}, signed},
		{mysqlUnsigned, TypeUint64, []any{1e20, "18446744073709551616"}, whole + " from 0 to 18446744073709551615"},
		{mysqlSmall, TypeInt8, []any{1e20, "9223372036854775808"}, whole + " from -128 to 127"},
		{mysqlSmall, TypeInt8, []any{200, 200.0, "200"}, ""}, // the database refuses it
	} {
		field := &Field{Name: "count", Label: "Count", Type: test.fieldType}
		for _, value := range test.values {
			invalid := field.CheckInteger(test.column, value)
			if test.want == "" {
				assert.Nil(t, invalid, "%s %T %v", test.fieldType, value, value)
				continue
			}
			if assert.NotNil(t, invalid, "%s %T %v", test.fieldType, value, value) {
				assert.Equal(t, &InvalidField{
					Field: "count", Rule: "type", Message: test.want, Params: map[string]any{"type": "integer"},
				}, invalid, "%s %T %v", test.fieldType, value, value)
			}
		}
	}
}

func TestCheckIntegerJSON(t *testing.T) {
	field := &Field{Name: "count", Type: TypeInt64}
	for text, valid := range map[string]bool{
		"2": true, "2.0": true, "-2.0": true, "1e3": true, "1E+16": true, "9007199254740993": true, "9007199254740992.0": true,
		"1.5": false, "1.00000000000000000001": false, "9007199254740993.5": false, "9007199254740993.0": false, "1e-400": false,
		"0.0": true, "0e-400": true,
	} {
		assert.Equal(t, valid, field.CheckIntegerJSON(text) == nil, text)
		assert.Nil(t, (&Field{Name: "price", Type: TypeFloat64}).CheckIntegerJSON(text), text)
	}
}

func TestExactInteger(t *testing.T) {
	for value, want := range map[any]any{
		"9007199254740993.0": int64(9007199254740993), " 900719925474099.3e1 ": int64(9007199254740993), "-2.0": int64(-2),
		"1.5": "1.5", "12": "12", "abc.e": "abc.e", "1e30": "1e30", 2.5: 2.5, nil: nil,
	} {
		assert.Equal(t, want, ExactInteger(value), "%v", value)
	}
}
