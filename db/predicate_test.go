package db

import (
	"encoding/json"
	"testing"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var modelSchemaJSON = `{
	"name": "model",
	"namespace": "models",
	"label_field": "name",
	"fields": [
		{
      "name": "name",
      "label": "Name",
      "type": "string",
      "unique": true
    },
		{
			"name": "cars",
			"label": "Cars",
			"type": "relation",
			"relation": {
				"type": "o2m",
				"schema": "car",
				"field": "model",
				"owner": true
			}
		}
	]
}`

var carSchemaJSON = `{
	"name": "car",
	"namespace": "cars",
	"label_field": "name",
	"fields": [
		{
      "name": "name",
      "label": "Name",
      "type": "string",
      "unique": true
    },
		{
			"name": "model",
			"label": "Model",
			"type": "relation",
			"relation": {
				"type": "o2m",
				"schema": "model",
				"field": "cars"
			}
		},
		{
			"name": "owner",
			"label": "Owner",
			"type": "relation",
			"relation": {
				"type": "o2m",
				"schema": "user",
				"field": "cars"
			}
		}
	]
}`

var userSchemaJSON = `{
  "name": "user",
  "namespace": "users",
  "label_field": "name",
  "fields": [
    {
      "name": "name",
      "label": "Name",
      "type": "string",
      "unique": true
    },
    {
      "name": "age",
      "label": "Age",
      "type": "uint"
    },
		{
			"name": "cars",
			"label": "Cars",
			"type": "relation",
			"relation": {
				"type": "o2m",
				"schema": "car",
				"field": "owner",
				"owner": true
			}
		}
  ]
}`

type filterArgs struct {
	name         string
	filter       string
	expectError  string
	expectResult []*Predicate
}
type filterArgsMap struct {
	filter       map[string]any
	expectResult []*Predicate
}

func TestClonePredicate(t *testing.T) {
	p := Or(
		EQ("name", "test"),
		And(
			EQ("age", 10),
			Or(
				EQ("name", "test"),
				EQ("name", "test2"),
			),
		),
	)
	p2 := p.Clone()
	assert.Equal(t, p, p2)
}

func TestCreateFieldPredicate(t *testing.T) {
	userSchema := &schema.Schema{}
	assert.Nil(t, json.Unmarshal([]byte(userSchemaJSON), userSchema))

	type args struct {
		field        string
		value        any
		expectError  string
		expectResult []*Predicate
	}

	tests := []args{
		{
			field:        "name",
			value:        "test",
			expectResult: []*Predicate{EQ("name", "test")},
		},
		{
			field:       "name",
			value:       utils.Must(entity.NewEntityFromJSON(`{"$eq": false}`)),
			expectError: "filter error: invalid value for field name.$eq (string) = false (bool)",
		},
		{
			field:        "name",
			value:        utils.Must(entity.NewEntityFromJSON(`{"$eq": "test"}`)),
			expectResult: []*Predicate{EQ("name", "test")},
		},
		{
			field:        "name",
			value:        utils.Must(entity.NewEntityFromJSON(`{"$neq": "test"}`)),
			expectResult: []*Predicate{NEQ("name", "test")},
		},
		{
			field:        "age",
			value:        utils.Must(entity.NewEntityFromJSON(`{"$gt": 1}`)),
			expectResult: []*Predicate{GT("age", float64(1))},
		},
		{
			field:        "age",
			value:        utils.Must(entity.NewEntityFromJSON(`{"$gte": 5}`)),
			expectResult: []*Predicate{GTE("age", float64(5))},
		},
		{
			field:        "age",
			value:        utils.Must(entity.NewEntityFromJSON(`{"$lt": 5}`)),
			expectResult: []*Predicate{LT("age", float64(5))},
		},
		{
			field:        "age",
			value:        utils.Must(entity.NewEntityFromJSON(`{"$lte": 5}`)),
			expectResult: []*Predicate{LTE("age", float64(5))},
		},
		{
			field:        "name",
			value:        utils.Must(entity.NewEntityFromJSON(`{"$like": "test%"}`)),
			expectResult: []*Predicate{Like("name", "test%")},
		},
		{
			field:       "name",
			value:       utils.Must(entity.NewEntityFromJSON(`{"$like": 1}`)),
			expectError: "filter error: invalid value for field name.$like (string) = 1 (float64)",
		},
		// NotLike operator tests
		{
			field:        "name",
			value:        utils.Must(entity.NewEntityFromJSON(`{"$notlike": "test%"}`)),
			expectResult: []*Predicate{NotLike("name", "test%")},
		},
		{
			field:       "name",
			value:       utils.Must(entity.NewEntityFromJSON(`{"$notlike": 123}`)),
			expectError: "filter error: invalid value for field name.$notlike (string) = 123 (float64)",
		},
		// Contains operator tests
		{
			field:        "name",
			value:        utils.Must(entity.NewEntityFromJSON(`{"$contains": "substr"}`)),
			expectResult: []*Predicate{Contains("name", "substr")},
		},
		{
			field:       "name",
			value:       utils.Must(entity.NewEntityFromJSON(`{"$contains": 123}`)),
			expectError: "filter error: invalid value for field name.$contains (string) = 123 (float64)",
		},
		// NotContains operator tests
		{
			field:        "name",
			value:        utils.Must(entity.NewEntityFromJSON(`{"$notcontains": "substr"}`)),
			expectResult: []*Predicate{NotContains("name", "substr")},
		},
		{
			field:       "name",
			value:       utils.Must(entity.NewEntityFromJSON(`{"$notcontains": 123}`)),
			expectError: "filter error: invalid value for field name.$notcontains (string) = 123 (float64)",
		},
		// ContainsFold operator tests (case-insensitive)
		{
			field:        "name",
			value:        utils.Must(entity.NewEntityFromJSON(`{"$containsfold": "SUBSTR"}`)),
			expectResult: []*Predicate{ContainsFold("name", "SUBSTR")},
		},
		{
			field:       "name",
			value:       utils.Must(entity.NewEntityFromJSON(`{"$containsfold": 123}`)),
			expectError: "filter error: invalid value for field name.$containsfold (string) = 123 (float64)",
		},
		// NotContainsFold operator tests (case-insensitive)
		{
			field:        "name",
			value:        utils.Must(entity.NewEntityFromJSON(`{"$notcontainsfold": "SUBSTR"}`)),
			expectResult: []*Predicate{NotContainsFold("name", "SUBSTR")},
		},
		{
			field:       "name",
			value:       utils.Must(entity.NewEntityFromJSON(`{"$notcontainsfold": 123}`)),
			expectError: "filter error: invalid value for field name.$notcontainsfold (string) = 123 (float64)",
		},
		{
			field:        "age",
			value:        utils.Must(entity.NewEntityFromJSON(`{"$in": [1, 2, 3]}`)),
			expectResult: []*Predicate{In("age", []any{float64(1), float64(2), float64(3)})},
		},
		{
			field:       "age",
			value:       utils.Must(entity.NewEntityFromJSON(`{"$in": 2}`)),
			expectError: "filter error: $in operator must be an array",
		},
		{
			field: "age",
			value: utils.Must(entity.NewEntityFromJSON(`{"$nin": [1, 2, 3]}`)),
			expectResult: []*Predicate{
				NotIn("age", []any{float64(1), float64(2), float64(3)}),
			},
		},
		{
			field:       "age",
			value:       utils.Must(entity.NewEntityFromJSON(`{"$nin": 2}`)),
			expectError: "filter error: $nin operator must be an array",
		},
		{
			field:        "age",
			value:        utils.Must(entity.NewEntityFromJSON(`{"$null": true}`)),
			expectResult: []*Predicate{Null("age", true)},
		},
		{
			field:        "age",
			value:        utils.Must(entity.NewEntityFromJSON(`{"$null": false}`)),
			expectResult: []*Predicate{Null("age", false)},
		},
		{
			field:       "age",
			value:       utils.Must(entity.NewEntityFromJSON(`{"$null": "ok"}`)),
			expectError: "filter error: $null operator must be a boolean",
		},
		{
			field:        "age",
			value:        5,
			expectResult: []*Predicate{EQ("age", 5)},
		},
		{
			field:       "age",
			value:       "five",
			expectError: "filter error: invalid value for field age (uint) = five (string)",
		},
		// Invalid operator test
		{
			field:       "name",
			value:       utils.Must(entity.NewEntityFromJSON(`{"$invalid": "test"}`)),
			expectError: "filter error: invalid operator $invalid for field name",
		},
	}

	for _, tt := range tests {
		t.Run(tt.field, func(t *testing.T) {
			f := userSchema.Field(tt.field)
			assert.NotNil(t, f)
			result, err := createFieldPredicate(f, tt.value)
			if err != nil {
				assert.Equal(t, tt.expectError, err.Error())
			}
			assert.Equal(t, tt.expectResult, result)
		})
	}
}

func TestCreateObjectPredicates(t *testing.T) {
	b := &schema.Builder{}

	modelSchema := &schema.Schema{}
	assert.Nil(t, json.Unmarshal([]byte(modelSchemaJSON), modelSchema))
	assert.NoError(t, modelSchema.Init(false))
	b.AddSchema(modelSchema)

	carSchema := &schema.Schema{}
	assert.Nil(t, json.Unmarshal([]byte(carSchemaJSON), carSchema))
	assert.NoError(t, carSchema.Init(false))
	b.AddSchema(carSchema)

	userSchema := &schema.Schema{}
	assert.Nil(t, json.Unmarshal([]byte(userSchemaJSON), userSchema))
	assert.NoError(t, userSchema.Init(false))
	b.AddSchema(userSchema)

	assert.NoError(t, b.Init())

	tests := []filterArgs{
		{
			name:         "empty",
			filter:       "{}",
			expectResult: []*Predicate{},
		},
		{
			name:        "invalid field",
			filter:      `{"invalid_field": "test"}`,
			expectError: "filter error: [field.not_found] schema 'user', field 'invalid_field': field 'invalid_field' is not defined in schema 'user'",
		},
		{
			name:         "single_field",
			filter:       `{"name": "test"}`,
			expectResult: []*Predicate{EQ("name", "test")},
		},
		{
			name: "single_field_multiple_condition",
			filter: `{
				"name": {
					"$neq": "test",
					"$like": "test%"
				}
			}`,
			expectResult: []*Predicate{And(
				NEQ("name", "test"),
				Like("name", "test%"),
			)},
		},
		{
			name: "multiple_field",
			filter: `{
				"name": "test",
				"age": {
					"$gt": 5
				}
			}`,
			expectResult: []*Predicate{
				EQ("name", "test"),
				GT("age", float64(5)),
			},
		},
		{
			name: "or",
			filter: `{
				"$or": [
					{"name": "test"},
					{"age": 5}
				]
			}`,
			expectResult: []*Predicate{
				Or(
					EQ("name", "test"),
					EQ("age", float64(5)),
				),
			},
		},
		{
			name: "or_field_multiple_field",
			filter: `{
				"$or": [
					{
						"name": {
							"$neq": "test",
							"$like": "test%"
						},
						"age": {
							"$lt": 10
						}
					},
					{"age": 5}
				]
			}`,
			expectResult: []*Predicate{
				Or(
					And(
						And(
							NEQ("name", "test"),
							Like("name", "test%"),
						),
						LT("age", float64(10)),
					),
					EQ("age", float64(5)),
				),
			},
		},
		{
			name: "and",
			filter: `{
				"name": {
					"$like": "test%",
					"$neq": "test2"
				},
				"$and": [
					{
						"name": {
							"$neq": "test2"
						}
					},
					{"age": 5}
				]
			}`,
			expectResult: []*Predicate{
				And(
					Like("name", "test%"),
					NEQ("name", "test2"),
				),
				And(
					NEQ("name", "test2"),
					EQ("age", float64(5)),
				),
			},
		},
		{
			name:        "or_invalid",
			filter:      `{"$or": {}}`,
			expectError: "invalid $or/$and value",
		},
		{
			name:        "invalid_value",
			filter:      `{"$or": [{"age": "five"}]}`,
			expectError: "filter error: invalid value for field age (uint) = five (string)",
		},
		{
			name: "relation_invalid_schema",
			filter: `{
				"cars.model": {
					"$like": "carmodel",
				}
			}`,
			expectError: "filter error: invalid value for field model.$like (relation) = carmodel (string)",
		},
		{
			name: "relation_invalid_format",
			filter: `{
				"cars.": {
					"$like": "carmodel",
				}
			}`,
			expectError: "filter error: cars. is not a valid relation field",
		},
		{
			name: "relation_invalid_field",
			filter: `{
				"groups.name": {
					"$like": "group1",
				}
			}`,
			expectError: "filter error: [field.not_found] schema 'user', field 'groups': field 'groups' is not defined in schema 'user'",
		},
		{
			name: "relation_invalid_field_type",
			filter: `{
				"age.name": {
					"$like": "group1",
				}
			}`,
			expectError: "filter error: age.name is not a relation field",
		},
		{
			name: "relation_invalid_last_field_type",
			filter: `{
				"cars.name2": {
					"$like": "group1",
				}
			}`,
			expectError: "filter error: [field.not_found] schema 'car', field 'name2': field 'name2' is not defined in schema 'car'",
		},
		{
			name: "relation",
			filter: `{
				"cars.model.name": {
					"$like": "carmodel"
				}
			}`,
			expectResult: []*Predicate{
				{Field: "cars.model.name", Operator: OpLike, Value: "carmodel"},
			},
		},
	}

	for _, tt := range tests {
		t.Run("predicates/"+tt.name, func(t *testing.T) {
			actual, err := createObjectPredicates(
				b,
				userSchema,
				utils.Must(entity.NewEntityFromJSON(tt.filter)),
			)
			if err != nil {
				assert.Equal(t, tt.expectError, err.Error())
			}
			assert.Equal(t, tt.expectResult, actual)
		})
	}
}

func TestCreatePredicatesFromFilterObject(t *testing.T) {
	testSchema := &schema.Schema{}
	assert.Nil(t, json.Unmarshal([]byte(userSchemaJSON), testSchema))
	tests := []filterArgs{
		{
			filter:       "{}",
			expectResult: []*Predicate{},
		},
		{
			filter:      "_",
			expectError: "filter error: Value looks like object, but can't find closing '}' symbol",
		},
	}

	for _, tt := range tests {
		t.Run("filter", func(t *testing.T) {
			actual, err := CreatePredicatesFromFilterObject(nil, testSchema, tt.filter)
			if err != nil {
				assert.Equal(t, tt.expectError, err.Error())
			}
			assert.Equal(t, tt.expectResult, actual)
		})
	}
}

func TestCreatePredicatesFromEmptyFilterObject(t *testing.T) {
	testSchema := &schema.Schema{}
	assert.Nil(t, json.Unmarshal([]byte(userSchemaJSON), testSchema))
	actual, err := CreatePredicatesFromFilterObject(nil, testSchema, "")
	assert.NoError(t, err)
	assert.Equal(t, []*Predicate{}, actual)
}

func TestCreatePredicatesFromFilterMap(t *testing.T) {
	testSchema := &schema.Schema{}
	assert.Nil(t, json.Unmarshal([]byte(userSchemaJSON), testSchema))
	tests := []filterArgsMap{
		{
			filter:       nil,
			expectResult: []*Predicate{},
		},
		{
			filter:       map[string]any{"name": "test"},
			expectResult: []*Predicate{EQ("name", "test")},
		},
		{
			filter:       map[string]any{"age": 5},
			expectResult: []*Predicate{EQ("age", 5)},
		},
	}

	for _, tt := range tests {
		t.Run("filter", func(t *testing.T) {
			actual, err := CreatePredicatesFromFilterMap(nil, testSchema, tt.filter)
			assert.NoError(t, err)
			assert.Equal(t, tt.expectResult, actual)
		})
	}
}

func TestCreatePredicatesFromRelationFilter(t *testing.T) {
	b := &schema.Builder{}

	// Add all schemas needed for relations
	modelSchema := &schema.Schema{}
	assert.Nil(t, json.Unmarshal([]byte(modelSchemaJSON), modelSchema))
	assert.NoError(t, modelSchema.Init(false))
	b.AddSchema(modelSchema)

	carSchema := &schema.Schema{}
	assert.Nil(t, json.Unmarshal([]byte(carSchemaJSON), carSchema))
	assert.NoError(t, carSchema.Init(false))
	b.AddSchema(carSchema)

	userSchema := &schema.Schema{}
	assert.Nil(t, json.Unmarshal([]byte(userSchemaJSON), userSchema))
	assert.NoError(t, userSchema.Init(false))
	b.AddSchema(userSchema)

	assert.NoError(t, b.Init())

	t.Run("nil filter returns nil", func(t *testing.T) {
		result, err := CreatePredicatesFromRelationFilter(b, userSchema, nil)
		assert.NoError(t, err)
		assert.Nil(t, result)
	})

	t.Run("valid filter", func(t *testing.T) {
		filter := map[string]any{"name": "test"}
		result, err := CreatePredicatesFromRelationFilter(b, userSchema, filter)
		assert.NoError(t, err)
		assert.Equal(t, []*Predicate{EQ("name", "test")}, result)
	})

	t.Run("filter with operators", func(t *testing.T) {
		filter := map[string]any{"age": map[string]any{"$gt": 18}}
		result, err := CreatePredicatesFromRelationFilter(b, userSchema, filter)
		assert.NoError(t, err)
		assert.Len(t, result, 1)
		assert.Equal(t, "age", result[0].Field)
		assert.Equal(t, OpGT, result[0].Operator)
	})
}

func TestCreateRelationFieldPredicates(t *testing.T) {
	// Test implicit PK filtering through createObjectPredicates
	// This tests the createRelationFieldPredicates function indirectly
	b := &schema.Builder{}

	// Add all schemas needed for relations
	modelSchema := &schema.Schema{}
	assert.Nil(t, json.Unmarshal([]byte(modelSchemaJSON), modelSchema))
	assert.NoError(t, modelSchema.Init(false))
	b.AddSchema(modelSchema)

	carSchema := &schema.Schema{}
	assert.Nil(t, json.Unmarshal([]byte(carSchemaJSON), carSchema))
	assert.NoError(t, carSchema.Init(false))
	b.AddSchema(carSchema)

	userSchema := &schema.Schema{}
	assert.Nil(t, json.Unmarshal([]byte(userSchemaJSON), userSchema))
	assert.NoError(t, userSchema.Init(false))
	b.AddSchema(userSchema)

	assert.NoError(t, b.Init())

	// Test relation field with direct value (implicit PK filter)
	t.Run("relation field with direct value", func(t *testing.T) {
		filter := `{"cars": 1}`
		result, err := CreatePredicatesFromFilterObject(b, userSchema, filter)
		assert.NoError(t, err)
		assert.Len(t, result, 1)
		assert.Equal(t, "cars", result[0].Field)
		assert.Equal(t, OpEQ, result[0].Operator)
		assert.Equal(t, float64(1), result[0].Value)
	})

	// Test relation field with $in operator
	t.Run("relation field with $in operator", func(t *testing.T) {
		filter := `{"cars": {"$in": [1, 2, 3]}}`
		result, err := CreatePredicatesFromFilterObject(b, userSchema, filter)
		assert.NoError(t, err)
		assert.Len(t, result, 1)
		assert.Equal(t, "cars", result[0].Field)
		assert.Equal(t, OpIN, result[0].Operator)
	})
}

func carFilterSchema(t *testing.T) (*schema.Builder, *schema.Schema) {
	schemas := map[string]*schema.Schema{}
	for _, definition := range []string{modelSchemaJSON, carSchemaJSON, userSchemaJSON} {
		s, err := schema.NewSchemaFromJSON(definition)
		require.NoError(t, err)
		schemas[s.Name] = s
	}
	sb, err := schema.NewBuilderFromSchemas(t.TempDir(), schemas)
	require.NoError(t, err)
	return sb, schemas["car"]
}

func TestFilterSpecialValues(t *testing.T) {
	sb, car := carFilterSchema(t)
	filter := func(object string) ([]*Predicate, error) {
		return CreatePredicatesFromFilterObject(sb, car, object)
	}

	for object, expected := range map[string]*Predicate{
		`{"name":null}`:           Null("name", true),
		`{"name":{"$eq":null}}`:   Null("name", true),
		`{"name":{"$neq":null}}`:  Null("name", false),
		`{"name":{"$in":[]}}`:     In("name", []any{}),
		`{"name":{"$nin":[]}}`:    NotIn("name", []any{}),
		`{"name":{"$in":["a"]}}`:  In("name", []any{"a"}),
		`{"name":{"$null":true}}`: Null("name", true),
	} {
		predicates, err := filter(object)
		require.NoError(t, err, object)
		assert.Equal(t, []*Predicate{expected}, predicates, object)
	}

	for _, object := range []string{
		`{"$or":[]}`, `{"$or":[{}]}`, `{"$and":[{},{}]}`, `{"$or":[{"$and":[{}]}]}`, `{"name":{"$eq":nope}}`,
	} {
		assert.NotPanics(t, func() {
			_, err := filter(object)
			require.Error(t, err, object)
		})
	}
}

func TestRelationFilterWithOperators(t *testing.T) {
	sb, car := carFilterSchema(t)
	object := `{"$or":[{"name":"a"},{"$and":[{"name":"b"},{"name":{"$like":"c%"}}]}]}`
	expected := utils.Must(CreatePredicatesFromFilterObject(sb, car, object))

	options, err := ParseRelationOptions(`{"users":{"filter":` + object + `}}`)
	require.NoError(t, err)
	predicates, err := CreatePredicatesFromRelationFilter(sb, car, options["users"].Filter)
	require.NoError(t, err)
	assert.Equal(t, expected, predicates)

	_, err = CreatePredicatesFromRelationFilter(sb, car, map[string]any{"$or": []any{"a"}})
	require.Error(t, err)
}
