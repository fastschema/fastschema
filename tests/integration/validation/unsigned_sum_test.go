package validation

import (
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

// The sums of uint and uint64 fields use different statements on MySQL and MariaDB, with
// the same results up to the limit.
func testUnsignedSums(t *testing.T, client db.Client) {
	model := u.Must(client.Model("item"))
	for _, field := range []string{"visits", "total"} {
		create := func(value any) any {
			return u.Must(model.Create(h.Ctx(), entity.New().Set("title", "Shirt").Set(field, value)))
		}
		stored := func(id any) any { return u.Must(model.Query(db.EQ("id", id)).First(h.Ctx())).Get(field) }
		update := func(data *entity.Entity, ids ...any) error {
			_, err := model.Mutation().Where(db.In("id", ids)).Update(h.Ctx(), data)
			return err
		}
		add := func(amount any) *entity.Entity { return entity.New().Set("$add", entity.New().Set(field, amount)) }

		for _, test := range []struct{ start, amount, want any }{
			{uint64(math.MaxInt64 - 1), 1, uint64(math.MaxInt64)}, {uint64(math.MaxInt64 - 5), 5.0, uint64(math.MaxInt64)},
			{uint64(math.MaxInt64), 0, uint64(math.MaxInt64)}, {uint64(math.MaxInt64), -1, uint64(math.MaxInt64 - 1)},
			{5, -3, 2}, {5, -5, 0}, {0, 0, 0}, {nil, 3, 3}, {nil, 0, 0},
		} {
			id := create(test.start)
			require.NoError(t, update(add(test.amount), id), "%s %v", field, test)
			assert.EqualValues(t, test.want, stored(id), "%s %v", field, test)
		}

		// MySQL adds to the new value and SQLite to the old one. PostgreSQL refuses two changes.
		if client.Dialect() != dialect.Postgres {
			added := u.If(client.Dialect() == dialect.MySQL, 13, 103)
			for name, change := range map[string]*entity.Entity{
				"plain":  add(3).Set(field, 10),
				"$set":   add(3).Set("$set", entity.New().Set(field, 10)),
				"$clear": add(u.If(client.Dialect() == dialect.MySQL, 13, 3)).Set("$clear", entity.New().Set(field, true)),
			} {
				id := create(100)
				require.NoError(t, update(change, id), "%s %s", field, name)
				assert.EqualValues(t, added, stored(id), "%s %s", field, name)
			}
		}
		id := create(5)
		require.NoError(t, update(add(1).Set("title", "Hat").Set("$clear", entity.New().Set("count", true)), id))
		assert.EqualValues(t, 6, stored(id))

		if client.Dialect() != dialect.MySQL {
			continue // these databases have no unsigned types
		}
		first, zero, last := create(5), create(0), create(7)
		assertNoInteger(t, update(add(-1), first, zero, last), field, "below 0")
		assertNoInteger(t, update(add(-1), create(nil)), field, "null below 0")
		largest := create(u.If[uint64](field == "visits", math.MaxInt64, math.MaxUint64))
		for _, amount := range []any{1, 1.0, int64(math.MaxInt64)} {
			assertNoInteger(t, update(add(amount), first, zero, largest, last), field, "too large")
		}
		for id, want := range map[any]any{first: 5, zero: 0, last: 7} {
			assert.EqualValues(t, want, stored(id), "no record is changed")
		}
	}
	_, err := model.Query().Get(h.Ctx())
	require.NoError(t, err)
}
