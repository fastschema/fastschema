package schema

import (
	"testing"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApplyUpdateSetters(t *testing.T) {
	s := &Schema{Name: "test", Namespace: "tests", LabelFieldName: "title", Fields: []*Field{
		{Name: "title", Type: TypeString},
		{Name: "secret", Type: TypeString, Setter: "$args.Exist && $args.Value != '' ? 'hash of ' + $args.Value : $undefined"},
		{Name: "slug", Type: TypeString, Setter: "$args.Entity.Get('title') != nil ? 'slug of ' + $args.Entity.Get('title') : $undefined"},
		{Name: "touched", Type: TypeString},
		{Name: "touching", Type: TypeString, Setter: "$args.Exist ? $args.Entity.Set('touched', 'yes').Get('touching') : $undefined"},
	}}
	require.NoError(t, s.Init(false))

	for name, test := range map[string]struct{ data, want string }{
		"plain":                  {`{"secret": "a"}`, `{"secret": "hash of a"}`},
		"$set":                   {`{"$set": {"secret": "a"}}`, `{"$set": {"secret": "hash of a"}}`},
		"$set without a value":   {`{"$set": {"secret": ""}}`, `{"$set": {}}`},
		"$set is last":           {`{"secret": "a", "$set": {"secret": "b"}}`, `{"secret": "hash of b", "$set": {"secret": "hash of b"}}`},
		"$set is first":          {`{"$set": {"secret": "b"}, "secret": "a"}`, `{"secret": "hash of a", "$set": {"secret": "hash of a"}}`},
		"last one has no value":  {`{"secret": "a", "$set": {"secret": ""}}`, `{"$set": {}}`},
		"other value in $set":    {`{"$set": {"title": "x"}}`, `{"$set": {"title": "x"}, "slug": "slug of x"}`},
		"setter changes another": {`{"$set": {"touching": "x"}}`, `{"$set": {"touching": "x"}, "touched": "yes"}`},
		"no setter, both ways":   {`{"touched": "a", "$set": {"touched": "b"}}`, `{"touched": "a", "$set": {"touched": "b"}}`},
		"$add and $clear":        {`{"$add": {"secret": 1}, "$clear": {"secret": true}}`, `{"$add": {"secret": 1}, "$clear": {"secret": true}}`},
		"$set is not an object":  {`{"secret": "a", "$set": 5}`, `{"secret": "hash of a", "$set": 5}`},
	} {
		t.Run(name, func(t *testing.T) {
			e := utils.Must(entity.NewEntityFromJSON(test.data))
			require.NoError(t, s.ApplyUpdateSetters(t.Context(), e))
			assert.JSONEq(t, test.want, e.String())
		})
	}
}

func TestApplyUpdateSettersError(t *testing.T) {
	s := createSchema("", "$args.Value + 5")
	require.NoError(t, s.Init(false))
	e := entity.New().Set("$set", entity.New().Set("field1", "a"))
	assert.ErrorContains(t, s.ApplyUpdateSetters(t.Context(), e), "field1")
}
