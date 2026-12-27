package schema_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func schemaWithField(field string) string {
	return `{"name": "item", "namespace": "items", "label_field": "name", "fields": [
		{"type": "string", "name": "name", "label": "Name"}, ` + field + `]}`
}

func TestInvalidRules(t *testing.T) {
	long := strings.Repeat("a", 1001)
	for name, test := range map[string]struct {
		field string
		codes []string
	}{
		"valid text":        {`{"type": "text", "name": "x", "validation": {"min_length": 0, "max_length": 0, "pattern": "a", "not_empty": false}}`, nil},
		"valid number":      {`{"type": "uint64", "name": "x", "validation": {"min": 5, "max": 18446744073709551615}}`, nil},
		"no rules":          {`{"type": "bool", "name": "x", "validation": {}}`, nil},
		"length of number":  {`{"type": "int", "name": "x", "validation": {"max_length": 5}}`, []string{schema.CodeFieldValidationTypeMismatch}},
		"pattern of enum":   {`{"type": "enum", "name": "x", "enums": [{"value": "a", "label": "A"}], "validation": {"pattern": "a"}}`, []string{schema.CodeFieldValidationTypeMismatch}},
		"not_empty of json": {`{"type": "json", "name": "x", "validation": {"not_empty": true}}`, []string{schema.CodeFieldValidationTypeMismatch}},
		"file":              {`{"type": "file", "name": "x", "validation": {"not_empty": true}}`, []string{schema.CodeFieldValidationTypeMismatch}},
		"min of text":       {`{"type": "string", "name": "x", "validation": {"min": 5}}`, []string{schema.CodeFieldValidationTypeMismatch}},
		"negative length":   {`{"type": "string", "name": "x", "validation": {"min_length": -1}}`, []string{schema.CodeFieldValidationLengthInvalid}},
		"length range":      {`{"type": "string", "name": "x", "validation": {"min_length": 3, "max_length": 2}}`, []string{schema.CodeFieldValidationRangeInvalid}},
		"number range":      {`{"type": "int64", "name": "x", "validation": {"min": 9007199254740993, "max": 9007199254740992}}`, []string{schema.CodeFieldValidationRangeInvalid}},
		"too large number":  {`{"type": "float64", "name": "x", "validation": {"max": 1e999}}`, []string{schema.CodeFieldValidationNumberInvalid}},
		"pattern":           {`{"type": "string", "name": "x", "validation": {"pattern": "(?=a)"}}`, []string{schema.CodeFieldValidationPatternInvalid}},
		"long pattern":      {`{"type": "string", "name": "x", "validation": {"pattern": "` + long + `"}}`, []string{schema.CodeFieldValidationPatternInvalid}},
		"unknown rule":      {`{"type": "string", "name": "x", "validation": {"minLength": 3, "max_length": 2}}`, []string{schema.CodeFieldValidationRuleUnknown}},
		"unknown null":      {`{"type": "string", "name": "x", "validation": {"minLength": null}}`, []string{schema.CodeFieldValidationRuleUnknown}},
		"capital letters":   {`{"type": "string", "name": "x", "validation": {"MAX_LENGTH": 2}}`, []string{schema.CodeFieldValidationRuleUnknown}},
		"unknown and wrong": {`{"type": "string", "name": "x", "validation": {"max": 2, "maximum": 2, "a": 1}}`, []string{
			schema.CodeFieldValidationRuleUnknown, schema.CodeFieldValidationRuleUnknown, schema.CodeFieldValidationTypeMismatch,
		}},
		"all at once": {`{"type": "string", "name": "x", "validation": {"min": 1, "min_length": -1, "pattern": "["}}`, []string{
			schema.CodeFieldValidationTypeMismatch, schema.CodeFieldValidationLengthInvalid, schema.CodeFieldValidationPatternInvalid,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "item.json"), []byte(schemaWithField(test.field)), 0o600))
			_, loadErr := schema.NewBuilderFromDir(dir)
			s := utils.Must(schema.NewSchemaFromJSON(schemaWithField(test.field)))
			err := s.Init(false)
			if test.codes == nil {
				assert.NoError(t, err)
				assert.NoError(t, loadErr)
				return
			}

			assert.Error(t, loadErr)
			var batch *schema.SchemaErrors
			require.ErrorAs(t, err, &batch)
			assert.Equal(t, test.codes, utils.Map(batch.FieldErrors, func(e *schema.FieldError) string {
				assert.Equal(t, "x", e.Field)
				return e.Code
			}))
		})
	}
}

// A rule that is dropped in silence would look like one that is used.
func TestUnknownRules(t *testing.T) {
	const want = "field 'x': the rule 'minLength' is not known, use one of min_length, max_length, min, max, pattern, not_empty, message"
	s := utils.Must(schema.NewSchemaFromJSON(schemaWithField(`{"type": "string", "name": "x", "validation": {"minLength": 3}}`)))
	assert.ErrorContains(t, s.ValidateRules(), want)
	assert.ErrorContains(t, s.Clone().ValidateRules(), want)
	merged := &schema.Field{Type: schema.TypeString}
	schema.MergeFields(merged, s.Field("x"))
	assert.ErrorContains(t, (&schema.Schema{Fields: []*schema.Field{merged}}).ValidateRules(), want)

	type Item struct {
		Name string `json:"name" fs.validation:"{'minLength': 3}"`
	}
	_, err := schema.CreateSchema(&Item{})
	assert.ErrorContains(t, err, "the rule 'minLength' is not known")

	// The keys do not stay from an older value.
	field := s.Field("x")
	require.NoError(t, json.Unmarshal([]byte(`{"validation": {"min_length": 3}}`), field))
	assert.NoError(t, s.ValidateRules())

	_, err = schema.NewSchemaFromJSON(schemaWithField(`{"type": "string", "name": "x", "validation": {"min_length": "3"}}`))
	assert.ErrorContains(t, err, "min_length")
	_, err = schema.NewSchemaFromJSON(schemaWithField(`{"type": "string", "name": "x", "validation": "a"}`))
	assert.Error(t, err)
}

func TestCloneOfRulesIsIndependent(t *testing.T) {
	field := ruleField(t, "string", `{"min_length": 1, "max_length": 2}`)
	clone := field.Clone()
	*clone.Validation.MinLength, *clone.Validation.MaxLength = 5, 6
	assert.Equal(t, []int{1, 2}, []int{*field.Validation.MinLength, *field.Validation.MaxLength})
	assert.Nil(t, ruleField(t, "string", `{}`).Clone().Validation.MinLength)
}

func TestRulesKeepTheirValues(t *testing.T) {
	const rules = `{"min":0,"max":18446744073709551615}`
	s := utils.Must(schema.NewSchemaFromJSON(schemaWithField(`{"type": "uint64", "name": "x", "validation": ` + rules + `}`)))
	file := filepath.Join(t.TempDir(), "item.json")
	require.NoError(t, s.SaveToFile(file))
	saved := utils.Must(schema.NewSchemaFromJSONFile(file)).Field("x")
	assert.JSONEq(t, rules, string(utils.Must(json.Marshal(saved.Validation))))
	assert.Contains(t, string(utils.Must(json.Marshal(saved))), rules)
	assert.NotContains(t, string(utils.Must(json.Marshal(s.Field("name")))), "validation")
}

func TestRulesFromStructTag(t *testing.T) {
	type Item struct {
		Name  string `json:"name" fs.validation:"{'min_length': 3, 'pattern': '^[a-z]+$', 'message': 'Use small letters'}"`
		Price uint64 `json:"price" fs.validation:"{'min': 9007199254740993, 'max': 18446744073709551615}"`
	}
	s, err := schema.CreateSchema(&Item{})
	require.NoError(t, err)
	assert.Equal(t, 3, *s.Field("name").Validation.MinLength)
	assert.Equal(t, "^[a-z]+$", s.Field("name").Validation.Pattern)
	assert.Equal(t, "Use small letters", s.Field("name").Validation.Message)
	assert.Equal(t, json.Number("9007199254740993"), s.Field("price").Validation.Min)
	assert.Equal(t, json.Number("18446744073709551615"), s.Field("price").Validation.Max)

	type Mismatch struct {
		Name string `json:"name" fs.validation:"{'min': 3}"`
	}
	_, err = schema.CreateSchema(&Mismatch{})
	assert.ErrorContains(t, err, schema.CodeFieldValidationTypeMismatch)

	type Format struct {
		Name string `json:"name" fs.validation:"{'min_length': 'x'}"`
	}
	_, err = schema.CreateSchema(&Format{})
	assert.ErrorContains(t, err, "format.name={'min_length': 'x'}: invalid validation format")
}

func ruleField(t *testing.T, fieldType, rules string) *schema.Field {
	t.Helper()
	field := &schema.Field{}
	require.NoError(t, json.Unmarshal([]byte(`{"name": "x", "label": "The value", "type": "`+fieldType+`", "validation": `+rules+`}`), field))
	return field
}

func TestCheckValue(t *testing.T) {
	type text string
	name := "ab"
	for _, test := range []struct {
		fieldType, rules string
		value            any
		message          string
	}{
		{"string", `{"max_length": 2}`, "\u00e9\U0001F600", ""},
		{"string", `{"max_length": 1}`, "\u00e9\U0001F600", "The value must have at most 1 character"},
		{"string", `{"max_length": 0}`, "a", "The value must have at most 0 characters"},
		{"string", `{"min_length": 3}`, &name, "The value must have at least 3 characters"},
		{"string", `{"min_length": 3}`, text("ab"), "The value must have at least 3 characters"},
		{"string", `{"min_length": 3}`, []byte("ab"), "The value must have at least 3 characters"},
		{"string", `{"min_length": 3}`, sql.NullString{String: "ab", Valid: true}, "The value must have at least 3 characters"},
		{"string", `{"min_length": 3}`, sql.NullString{}, ""},
		{"string", `{"min_length": 3}`, (*string)(nil), ""},
		{"string", `{"min_length": 3}`, true, "The value must be a text"},
		{"text", `{"not_empty": true}`, "\t \u00a0", "The value must not be empty"},
		{"string", `{"pattern": "b"}`, "abc", ""},
		{"string", `{"pattern": "^b"}`, "abc", "The value does not have the expected format"},
		{"string", `{"pattern": "^b", "message": "Begin with b"}`, "abc", "Begin with b"},
		{"uint64", `{"max": 18446744073709551614}`, uint64(math.MaxUint64), "The value must be at most 18446744073709551614"},
		{"uint64", `{"max": 18446744073709551614}`, uint64(math.MaxUint64 - 1), ""},
		{"int64", `{"max": 9007199254740992}`, int64(9007199254740993), "The value must be at most 9007199254740992"},
		{"int64", `{"min": -9223372036854775808}`, int64(math.MinInt64), ""},
		{"int64", `{"min": 1}`, -1.0, "The value must be at least 1"},
		{"int", `{"min": 1}`, "0", "The value must be at least 1"},
		{"int64", `{"max": 9007199254740992}`, "9007199254740993.0", "The value must be at most 9007199254740992"},
		{"int64", `{"max": 9007199254740992}`, "9.007199254740993e15", "The value must be at most 9007199254740992"},
		{"int64", `{"max": 9007199254740993}`, "9007199254740993." + strings.Repeat("0", 200), ""},
		{"int64", `{"max": 9007199254740993.0}`, int64(9007199254740994), "The value must be at most 9007199254740993.0"},
		{"int64", `{"min": -9007199254740992}`, "-9007199254740993.0", "The value must be at least -9007199254740992"},
		{"uint64", `{"max": 18446744073709551614}`, "18446744073709551615.0", "The value must be at most 18446744073709551614"},
		{"int64", `{"max": 5}`, "9007199254740993." + strings.Repeat("0", 5000), "The value must be a number"},
		{"int64", `{"max": 5}`, "1e999999999", "The value must be a number"},
		{"int64", `{"max": 5}`, "0e999999999", ""},
		{"float64", `{"min": 1e23}`, 1e23, ""},
		{"float64", `{"min": 1e23}`, "1e23", ""},
		{"float64", `{"max": 0.5}`, ".5", ""},
		{"float64", `{"max": 5}`, "+6.", "The value must be at most 5"},
		{"float64", `{"max": 5}`, ".", "The value must be a number"},
		{"int", `{"min": 1}`, "0x5", "The value must be a number"},
		{"int", `{"min": 1}`, " 5", "The value must be a number"},
		{"int", `{"min": 0}`, true, "The value must be a number"},
		{"float64", `{"max": 10.5}`, 10.5, ""},
		{"float64", `{"max": 10.5}`, 10.500001, "The value must be at most 10.5"},
		{"float64", `{"max": 10.5}`, math.NaN(), "The value must be a number"},
		{"float64", `{"max": 10.5}`, "NaN", "The value must be a number"},
		{"float64", `{"max": 10.5}`, math.Inf(1), "The value must be at most 10.5"},
		{"float32", `{"max": 10.1}`, float32(10.1), ""},
		// A float64 column gets all digits of the nearest float32.
		{"float64", `{"max": 0.8}`, float32(0.8), "The value must be at most 0.8"},
		{"float64", `{"min": 0.8}`, float32(0.8), ""},
		{"float64", `{"min": 0.7}`, float32(0.7), "The value must be at least 0.7"},
		{"float64", `{"max": 0.5}`, float32(0.5), ""},
		{"bool", `{}`, true, ""},
	} {
		field := ruleField(t, test.fieldType, test.rules)
		for _, initialized := range []bool{false, true} {
			if initialized {
				require.NoError(t, field.Init())
			}
			invalid := field.CheckValue(test.value)
			if test.message == "" {
				assert.Empty(t, invalid, "%v %s", test.value, test.rules)
			} else if assert.Len(t, invalid, 1, "%v %s", test.value, test.rules) {
				assert.Equal(t, test.message, invalid[0].Message)
			}
		}
	}
}

func TestCheckValuesOfMultipleField(t *testing.T) {
	field := ruleField(t, "string", `{"min_length": 2, "max_length": 3}`)
	field.IsMultiple = true
	assert.Empty(t, field.CheckValue([]any{"ab", "abc", nil}))
	assert.Empty(t, field.CheckValue([]any{}))
	assert.Len(t, field.CheckValue([]any{"ab", "a", "", "abcd"}), 2)
	assert.Len(t, field.CheckValue([]string{"a"}), 1)
	assert.Equal(t, "type", field.CheckValue([]any{[]any{"ab"}})[0].Rule)
	assert.Equal(t, "min_length", field.CheckValue("a")[0].Rule)
}

func TestCheckSum(t *testing.T) {
	for _, test := range []struct {
		fieldType, rules string
		current, added   any
		rule             string
	}{
		{"int64", `{"max": 9223372036854775807}`, int64(math.MaxInt64), int64(1), "max"},
		{"int64", `{"max": 9223372036854775807}`, int64(math.MaxInt64 - 1), 1.0, ""},
		{"uint64", `{"min": 0}`, []byte("2"), -3.0, "min"},
		{"uint64", `{"min": 5}`, nil, 4, "min"},
		{"float64", `{"max": 0.8}`, 0.1, 0.7, ""},
		{"float32", `{"max": 0.3}`, float32(0.1), 0.2, ""},
		{"float64", `{"max": 0.8}`, 0.7, float32(0.1), "max"},
		{"float64", `{"max": 1}`, 0.5, math.NaN(), "type"},
		{"int", `{"max": 1}`, 0, "x", "type"},
		{"string", `{"max_length": 1}`, "a", 1, "type"},
	} {
		invalid := ruleField(t, test.fieldType, test.rules).CheckSum(test.current, test.added)
		if test.rule == "" {
			assert.Empty(t, invalid, "%v", test)
		} else if assert.Len(t, invalid, 1, "%v", test) {
			assert.Equal(t, test.rule, invalid[0].Rule)
		}
	}
	assert.Empty(t, (&schema.Field{Type: schema.TypeInt}).CheckSum(1, 1))
}

func TestValidationErrorJSON(t *testing.T) {
	invalid := ruleField(t, "string", `{"max_length": 1}`).CheckValue("secret")
	invalid = append(invalid, ruleField(t, "uint64", `{"max": 18446744073709551614}`).CheckValue(uint64(math.MaxUint64))...)
	err := schema.NewValidationError(invalid)
	found := schema.AsValidationError(errors.Join(errors.New("x"), err))
	require.NotNil(t, found)
	assert.JSONEq(t, `{
		"code": "VALIDATION_FAILED",
		"message": "The value must have at most 1 character; The value must be at most 18446744073709551614",
		"data": {"fields": [
			{"field": "x", "rule": "max_length", "message": "The value must have at most 1 character", "params": {"max_length": 1}},
			{"field": "x", "rule": "max", "message": "The value must be at most 18446744073709551614", "params": {"max": 18446744073709551614}}
		]}
	}`, string(utils.Must(json.Marshal(found))))
	assert.NotContains(t, err.Error(), "secret")

	assert.NoError(t, schema.NewValidationError(nil))
	assert.Nil(t, schema.AsValidationError(errors.New("x")))
	assert.Nil(t, schema.AsValidationError(nil))
}

func TestSameRules(t *testing.T) {
	none := &schema.Field{Type: schema.TypeInt64}
	assert.True(t, none.SameRules(ruleField(t, "int64", `{}`)))
	assert.True(t, ruleField(t, "int64", `{"min": 1, "max": 1e2}`).SameRules(ruleField(t, "int64", `{"min": 1.0, "max": 100}`)))
	assert.True(t, ruleField(t, "string", `{"min_length": 1}`).SameRules(ruleField(t, "string", `{"min_length": 1}`)))
	for _, rules := range []string{
		`{"min_length": 1}`, `{"min_length": 2}`, `{"max_length": 1}`, `{"min": 0}`, `{"max": 9007199254740993}`,
		`{"max": 9007199254740992}`, `{"pattern": "a"}`, `{"not_empty": true}`, `{"message": "a"}`,
	} {
		field := ruleField(t, "int64", rules)
		assert.False(t, none.SameRules(field), rules)
		assert.False(t, field.SameRules(none), rules)
		assert.False(t, field.SameRules(ruleField(t, "int64", `{"min_length": 3, "max": 9007199254740994}`)), rules)
	}
}
