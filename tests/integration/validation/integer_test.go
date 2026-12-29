package validation

import (
	"math"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/errors"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assertNoInteger checks the answer for a value that an integer field cannot have.
func assertNoInteger(t *testing.T, err error, field string, msg ...any) {
	t.Helper()
	invalid := schema.AsValidationError(err)
	if !assert.NotNil(t, invalid, "%v: %v", msg, err) {
		return
	}
	assert.Equal(t, 400, invalid.Status, msg...)
	var data *schema.ValidationError
	require.True(t, errors.As(invalid, &data))
	assert.Equal(t, field, data.Fields[0].Field, msg...)
}

func testIntegers(t *testing.T, client db.Client) {
	model := u.Must(client.Model("item"))
	isSQLite := client.Dialect() == dialect.SQLite
	create := func(count any) any {
		return u.Must(model.Create(h.Ctx(), entity.New().Set("title", "Shirt").Set("count", count)))
	}
	stored := func(id any) any { return u.Must(model.Query(db.EQ("id", id)).First(h.Ctx())).Get("count") }

	for _, field := range []string{"count", "total", "small", "points"} {
		refused := []any{1.5, -0.5, "1.5", 1e20, 1e300, math.Inf(1), uint64(math.MaxUint64)}
		if isSQLite && field != "points" {
			// The rules of "points", and the other databases, have their own answer.
			refused = append(refused, "abc", "", "0x10")
		}
		for _, value := range refused {
			if field == "total" && value == uint64(math.MaxUint64) && client.Dialect() == dialect.MySQL {
				continue
			}
			_, err := model.Create(h.Ctx(), entity.New().Set("title", "Shirt").Set(field, value))
			assertNoInteger(t, err, field, field, value)
			for _, data := range []*entity.Entity{
				entity.New().Set(field, value),
				entity.New().Set("$set", entity.New().Set(field, value)),
			} {
				id := create(5)
				_, err := model.Mutation().Where(db.EQ("id", id)).Update(h.Ctx(), data)
				assertNoInteger(t, err, field, field, data)
				assert.EqualValues(t, 5, stored(id))
			}
		}
		for _, amount := range []any{0.5, -1.5, 1e20} {
			id := create(5)
			_, err := model.Mutation().Where(db.EQ("id", id)).
				Update(h.Ctx(), entity.New().Set("$add", entity.New().Set(field, amount)))
			assertNoInteger(t, err, field, field, amount)
		}
	}

	for _, value := range []any{2.0, 2, uint8(2), "2"} {
		assert.EqualValues(t, 2, stored(create(value)))
	}
	assert.Nil(t, stored(create(nil)))
	if client.Dialect() != dialect.Postgres {
		assert.EqualValues(t, 9007199254740993, stored(create("9007199254740993.0")))
	}

	// The numbers of JSON are floats, which do not have all digits of these sums.
	for _, test := range []struct {
		start  int64
		amount any
		want   int64
	}{
		{9007199254740993, 1.0, 9007199254740994}, {9007199254740993, 2.0, 9007199254740995},
		{math.MaxInt64 - 1, 1.0, math.MaxInt64}, {math.MinInt64 + 1, -1.0, math.MinInt64}, {5, -7.0, -2},
	} {
		if client.Dialect() == dialect.MySQL {
			test.amount = int(test.amount.(float64)) // MySQL adds a float inexactly
		}
		id := create(test.start)
		_, err := model.Mutation().Where(db.EQ("id", id)).
			Update(h.Ctx(), entity.New().Set("$add", entity.New().Set("count", test.amount)))
		require.NoError(t, err)
		assert.Equal(t, test.want, stored(id))
	}

	// All records keep their values if the sum of one is too large.
	other, largest := create(5), create(int64(math.MaxInt64))
	_, err := model.Mutation().Where(db.In("id", []any{other, largest})).
		Update(h.Ctx(), entity.New().Set("$add", entity.New().Set("count", 1)))
	assert.Error(t, err)
	if isSQLite {
		assertNoInteger(t, err, "count")
	}
	assert.EqualValues(t, 5, stored(other))
	assert.EqualValues(t, int64(math.MaxInt64), stored(largest))
	_ = u.Must(model.Query().Get(h.Ctx()))
}
