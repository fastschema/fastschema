package schema_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The database fills in the default, so no later check would find the mistake.
func TestDefaultHasToFollowTheRules(t *testing.T) {
	for _, test := range []struct {
		fieldType, rules, value string
		message                 string
	}{
		{"string", `{"min_length": 3}`, `"x"`, "The value must have at least 3 characters"},
		{"string", `{"min_length": 1}`, `"x"`, ""},
		{"text", `{"not_empty": true}`, `""`, "The value must not be empty"},
		{"string", `{"max_length": 1, "pattern": "^b", "message": "Begin with b"}`, `"ab"`, "The value must have at most 1 character; Begin with b"},
		{"string", `{"min_length": 3}`, `null`, ""},
		{"string", `{}`, `""`, ""},
		{"int", `{"min": 1}`, `0`, "The value must be at least 1"},
		{"int", `{"min": 0}`, `0`, ""},
		{"int", `{"max": 1000000}`, `1000000`, ""},
		{"int", `{"max": 5}`, `"6"`, "The value must be at most 5"},
		{"int", `{"max": 5}`, `"5"`, ""},
		{"int64", `{"max": 9007199254740993}`, `"9007199254740993"`, ""},
		{"int64", `{"max": 9007199254740992}`, `"9007199254740993"`, "The value must be at most 9007199254740992"},
		{"int", `{"max": 5}`, `"many"`, "The value must be a number"},
		{"int", `{"max": 5}`, `" 5 "`, ""},
		{"int", `{"max": 5}`, `[5]`, "The value must be a number"},
		{"float64", `{"max": 0.5}`, `".5"`, ""},
		// The databases store 1 and 0.
		{"int", `{"min": 1}`, `true`, ""},
		{"int", `{"min": 1}`, `false`, "The value must be at least 1"},
		{"float32", `{"max": 0.3}`, `0.3`, ""},
		{"float64", `{"max": 0.3}`, `0.30000001`, "The value must be at most 0.3"},
		// The databases store the digits of a number for a text field.
		{"string", `{"max_length": 2}`, `55`, ""},
		{"string", `{"max_length": 2}`, `555`, "The value must have at most 2 characters"},
		// The databases store different texts for these.
		{"string", `{"max_length": 9}`, `true`, "The value must be a text"},
		{"string", `{"max_length": 9}`, `1000000`, "The value must be a text"},
		{"string", `{"max_length": 7}`, `"1000000"`, ""},
	} {
		t.Run(fmt.Sprintf("%s %s %s", test.fieldType, test.rules, test.value), func(t *testing.T) {
			for _, optional := range []bool{true, false} {
				content := schemaWithField(fmt.Sprintf(
					`{"type": "%s", "name": "x", "label": "The value", "optional": %t, "default": %s, "validation": %s}`,
					test.fieldType, optional, test.value, test.rules,
				))
				dir := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(dir, "item.json"), []byte(content), 0o600))
				_, fileErr := schema.NewBuilderFromDir(dir)
				s := utils.Must(schema.NewSchemaFromJSON(content))
				for _, err := range []error{s.ValidateRules(), s.Validate(), fileErr} {
					if test.message == "" {
						assert.NoError(t, err)
						continue
					}
					assert.ErrorContains(t, err, "[field.validation.default_invalid]")
					assert.ErrorContains(t, err, "the default breaks the rules of the field: "+test.message)
				}
			}
		})
	}
}

func TestDefaultOfFieldFromGoCode(t *testing.T) {
	// The migrations write such a default as SQL.
	type Expr string
	check := func(fieldType, rules string, value any, change ...func(*schema.Field)) error {
		field := ruleField(t, fieldType, rules)
		field.Default = value
		for _, change := range change {
			change(field)
		}
		return (&schema.Schema{Name: "item", Fields: []*schema.Field{field}}).ValidateRules()
	}

	assert.ErrorContains(t, check("int8", `{"min": 1}`, int8(0)), "must be at least 1")
	assert.ErrorContains(t, check("uint64", `{"max": 5}`, uint64(6)), "must be at most 5")
	assert.ErrorContains(t, check("uint64", `{"max": 5}`, json.Number("6")), "must be at most 5")
	assert.NoError(t, check("float32", `{"max": 0.8}`, float32(0.8)))
	// The migration has the text 0.8, not the nearest float32.
	assert.NoError(t, check("float64", `{"max": 0.8}`, float32(0.8)))
	assert.NoError(t, check("string", `{"max_length": 5}`, Expr("LOWER('A LONG TEXT')")))
	assert.NoError(t, check("int", `{"min": 1}`, map[string]Expr{"mysql": "(1 + 1)"}))

	// The database gets the default as it is, but the rules are for the value before the
	// setter.
	assert.NoError(t, check("string", `{"max_length": 5}`, "the hash of a secret", func(field *schema.Field) {
		field.Setter = "$hash($args.Value)"
	}))
	// Mistakes in the rules are enough to report.
	err := check("string", `{"min_length": 3, "max_length": 2}`, "x")
	assert.ErrorContains(t, err, schema.CodeFieldValidationRangeInvalid)
	assert.NotContains(t, err.Error(), schema.CodeFieldValidationDefaultInvalid)
}

func TestDefaultFromStructTag(t *testing.T) {
	type Valid struct {
		Name  string  `json:"name" fs:"default=hello" fs.validation:"{'min_length': 5}"`
		Price float32 `json:"price" fs:"default=10.1" fs.validation:"{'max': 10.1}"`
	}
	_, err := schema.CreateSchema(&Valid{})
	assert.NoError(t, err)

	type Item struct {
		Name string `json:"name" fs:"default=hello" fs.validation:"{'min_length': 6}"`
	}
	_, err = schema.CreateSchema(&Item{})
	assert.ErrorContains(t, err, schema.CodeFieldValidationDefaultInvalid)
}
