package validation

import (
	"fmt"
	"math"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	u "github.com/fastschema/fastschema/pkg/utils"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testLimitedSums checks the sums of booleans and floats that the field cannot have.
func testLimitedSums(t *testing.T, client h.DBClient) {
	model := u.Must(client.C.Model("item"))
	isPostgres := client.C.Dialect() == dialect.Postgres
	update := func(field string, amount any, ids ...any) error {
		_, err := model.Mutation().Where(db.In("id", ids)).
			Update(h.Ctx(), entity.New().Set("$add", entity.New().Set(field, amount)))
		return err
	}
	stored := func(id any, field string) any {
		return u.Must(model.Query(db.EQ("id", id)).First(h.Ctx())).Get(field)
	}

	for _, test := range []struct {
		field         string
		start, amount any
		want          any // nil if the sum is refused
	}{
		{"done", false, 1, true}, {"done", nil, 1.0, true}, {"done", true, -1, false}, {"done", true, 0, true},
		{"done", true, 1, nil}, {"done", false, -1, nil}, {"done", nil, 2, nil}, {"done", true, 1.0, nil}, {"done", true, 300, nil},
		{"ratio", 1.5, 1, 2.5}, {"ratio", nil, 0.5, 0.5}, {"ratio", 0, math.MaxFloat64, math.MaxFloat64},
		{"ratio", 1.7e308, 1.7e308, nil}, {"ratio", -1.7e308, -1.7e308, nil}, {"ratio", 1, math.Inf(1), nil}, {"ratio", 1, math.NaN(), nil},
		{"part", 1.5, 1.5, float32(3)}, {"part", 0, 3.4028235e38, float32(math.MaxFloat32)}, {"part", 3e38, 3e38, nil}, {"part", -3e38, -3e38, nil},
		{"part", 1, 1e300, nil},
	} {
		msg := fmt.Sprintf("%s %v + %v (%T)", test.field, test.start, test.amount, test.amount)
		if isPostgres && test.field == "done" {
			test.want = nil // it has no sums of booleans
		}
		create := func(start any) any {
			return u.Must(model.Create(h.Ctx(), entity.New().Set("title", "sums").Set(test.field, start)))
		}
		id, other := create(test.start), create(nil)
		before := stored(id, test.field)
		if test.want != nil {
			require.NoError(t, update(test.field, test.amount, id), msg)
			assert.Equal(t, test.want, stored(id, test.field), msg)
			continue
		}
		assertRefused(t, update(test.field, test.amount, id), test.field, msg)
		assertRefused(t, update(test.field, test.amount, other, id), test.field, msg)
		assert.Equal(t, before, stored(id, test.field), msg)
		assert.Nil(t, stored(other, test.field), msg)
	}
}
