package validation

import (
	"fmt"
	"math"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The amounts are floats, like the numbers of JSON.
func testExactSums(t *testing.T, client db.Client) {
	model := u.Must(client.Model("item"))
	for _, test := range []struct {
		field  string
		start  any
		amount float64
		want   any
	}{
		{"count", int64(9007199254740993), 1, int64(9007199254740994)}, {"count", int64(9007199254740993), 2, int64(9007199254740995)},
		{"count", int64(math.MaxInt64 - 1), 1, int64(math.MaxInt64)}, {"count", int64(math.MinInt64 + 1), -1, int64(math.MinInt64)},
		{"count", 5, -7, int64(-2)}, {"count", nil, 3, int64(3)}, {"total", uint64(9007199254740993), 1, uint64(9007199254740994)},
		{"visits", uint64(math.MaxInt64 - 1), 1, uint(math.MaxInt64)}, {"visits", 5, -3, uint(2)}, {"visits", nil, 3, uint(3)},
	} {
		id := u.Must(model.Create(h.Ctx(), entity.New().Set("title", "Shirt").Set(test.field, test.start)))
		_, err := model.Mutation().Where(db.EQ("id", id)).
			Update(h.Ctx(), entity.New().Set("$add", entity.New().Set(test.field, test.amount)))
		require.NoError(t, err, "%v", test)
		assert.EqualValues(t, test.want, u.Must(model.Query(db.EQ("id", id)).First(h.Ctx())).Get(test.field), "%v", test)
	}
}

func testIntegerLimits(t *testing.T, client db.Client) {
	model := u.Must(client.Model("item"))
	const signed, whole = "from -9223372036854775808 to 9223372036854775807", "must be a whole number "
	limits := map[string]string{"count": signed, "total": signed, "visits": signed, "small": signed, "medium": signed}
	largest := map[string]any{"count": int64(math.MaxInt64), "total": uint64(math.MaxInt64), "visits": uint64(math.MaxInt64)}
	switch client.Dialect() {
	case dialect.MySQL:
		limits["total"], limits["visits"] = "from 0 to 18446744073709551615", "from 0 to 9223372036854775807"
		limits["small"], limits["medium"] = "from -128 to 127", "from -2147483648 to 2147483647"
		largest["total"], largest["small"], largest["medium"] = uint64(math.MaxUint64), 127, math.MaxInt32
	case dialect.Postgres:
		limits["small"], limits["medium"] = "from -32768 to 32767", "from -2147483648 to 2147483647"
		largest["small"], largest["medium"] = math.MaxInt16, math.MaxInt32
	}
	assertLimit := func(err error, field string) {
		t.Helper()
		assertNoInteger(t, err, field, field)
		if invalid := schema.AsValidationError(err); invalid != nil {
			assert.Contains(t, fmt.Sprintf("%+v", *invalid.Data.(*schema.ValidationError).Fields[0]), whole+limits[field])
		}
	}

	for field := range limits {
		_, err := model.Create(h.Ctx(), entity.New().Set("title", "Shirt").Set(field, 1e20))
		assertLimit(err, field)
	}
	for field, value := range largest {
		create := func(value any) any {
			return u.Must(model.Create(h.Ctx(), entity.New().Set("title", "Shirt").Set(field, value)))
		}
		other, id := create(5), create(value)
		for _, amount := range []any{1, 1.0} {
			_, err := model.Mutation().Where(db.In("id", []any{other, id})).
				Update(h.Ctx(), entity.New().Set("$add", entity.New().Set(field, amount)))
			assertLimit(err, field)
		}
		assert.EqualValues(t, 5, u.Must(model.Query(db.EQ("id", other)).First(h.Ctx())).Get(field))
		if field != "small" { // the column of PostgreSQL is larger than the type
			assert.EqualValues(t, value, u.Must(model.Query(db.EQ("id", id)).First(h.Ctx())).Get(field))
		}
	}

	// The amount can be larger than the column, the sum decides.
	if _, limited := largest["medium"]; limited {
		id := u.Must(model.Create(h.Ctx(), entity.New().Set("title", "Shirt").Set("medium", 1)))
		change := func(amount any) error {
			_, err := model.Mutation().Where(db.EQ("id", id)).
				Update(h.Ctx(), entity.New().Set("$add", entity.New().Set("medium", amount)))
			return err
		}
		stored := func() any { return u.Must(model.Query(db.EQ("id", id)).First(h.Ctx())).Get("medium") }
		for _, amount := range []any{3000000000, 3e9, -3e9, int64(math.MaxInt64), int64(math.MinInt64)} {
			assertLimit(change(amount), "medium")
		}
		assert.EqualValues(t, 1, stored())
		require.NoError(t, change(-2147483649))
		assert.EqualValues(t, math.MinInt32, stored())
		require.NoError(t, change(int64(math.MaxUint32)))
		assert.EqualValues(t, math.MaxInt32, stored())
	}

	// Nothing is stored that can not be read again.
	tooLarge := uint64(math.MaxInt64 + 1)
	_, err := model.Create(h.Ctx(), entity.New().Set("title", "Shirt").Set("visits", tooLarge))
	assertLimit(err, "visits")
	for _, data := range []*entity.Entity{entity.New().Set("visits", tooLarge), entity.New().Set("visits", "9223372036854775808")} {
		_, err = model.Mutation().Update(h.Ctx(), entity.New().Set("$set", data))
		assertLimit(err, "visits")
	}
	_, err = model.Query().Get(h.Ctx())
	require.NoError(t, err)

	// An error of another field is not about the sum.
	if client.Dialect() == dialect.MySQL {
		_, err = model.Mutation().Update(h.Ctx(),
			entity.New().Set("$set", entity.New().Set("small", 1000)).Set("$add", entity.New().Set("medium", 0)))
		assert.Error(t, err)
		assert.Nil(t, schema.AsValidationError(err))
	}
}
