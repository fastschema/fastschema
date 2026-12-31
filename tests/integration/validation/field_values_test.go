package validation

import (
	"fmt"
	"math"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	u "github.com/fastschema/fastschema/pkg/utils"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	sampleTime = "2026-01-02T03:04:05Z"
	sampleUUID = "550e8400-e29b-41d4-a716-446655440001"
)

// testAmounts checks that $add refuses fields that no database can add a number to.
func testAmounts(t *testing.T, client db.Client) {
	model := u.Must(client.Model("item"))
	create := func(title, values string) any {
		return u.Must(model.CreateFromJSON(h.Ctx(), `{"title": "`+title+`", "count": 5`+values+`}`))
	}
	full := create("sum", `, "opened": "`+sampleTime+`", "token": "`+sampleUUID+`"`)
	ids := []any{full, create("sum", "")}
	unchanged := func(msg ...any) {
		t.Helper()
		for i, id := range ids {
			record := u.Must(model.Query(db.EQ("id", id)).First(h.Ctx()))
			assert.EqualValues(t, 5, record.Get("count"), msg...)
			assert.Equal(t, i == 0, record.Get("opened") != nil, msg...)
			assert.Equal(t, i == 0, record.Get("token") != nil, msg...)
			_, err := record.ToJSON()
			assert.NoError(t, err, msg...)
		}
	}

	for _, field := range []string{"opened", "token", entity.FieldCreatedAt, entity.FieldUpdatedAt, entity.FieldDeletedAt} {
		for _, amount := range []any{1, 0, -1.5, 20260102030405, "1", true, nil, sampleTime} {
			for _, predicate := range []*db.Predicate{db.EQ("id", ids[0]), db.EQ("id", ids[1]), db.EQ("title", "sum")} {
				data := entity.New().Set("count", 6).Set("$add", entity.New().Set(field, amount))
				_, err := model.Mutation().Where(predicate).Update(h.Ctx(), data)
				assertRefused(t, err, field, field, amount)
			}
		}
		unchanged(field)
	}

	_, err := model.Mutation().Where(db.EQ("title", "sum")).
		Update(h.Ctx(), u.Must(entity.NewEntityFromJSON(`{"$add": {"count": 1, "visits": 2, "price": 0.5}}`)))
	require.NoError(t, err)
	assert.EqualValues(t, 6, u.Must(model.Query(db.EQ("id", full)).First(h.Ctx())).Get("count"))

	// These databases add to a number in a text.
	if client.Dialect() != dialect.Postgres {
		id := create("text", `, "code": "5"`)
		require.NoError(t, add(t, client, id, `{"$add": {"code": 1}}`))
		assert.Contains(t, []any{"6", "6.0"}, u.Must(model.Query(db.EQ("id", id)).First(h.Ctx())).Get("code"))
	}
}

// testTimes checks that a time field only stores what is read as a time again. The other
// databases check it on their own.
func testTimes(t *testing.T, client db.Client) {
	model := u.Must(client.Model("item"))
	isSQLite := client.Dialect() == dialect.SQLite
	create := func(value any) (any, error) {
		return model.Create(h.Ctx(), entity.New().Set("title", "time").Set("opened", value))
	}
	stored := func(id any) any {
		record := u.Must(model.Query(db.EQ("id", id)).First(h.Ctx()))
		_, err := record.ToJSON()
		require.NoError(t, err)
		if value, ok := record.Get("opened").(time.Time); ok {
			return value.UTC().Format(time.RFC3339)
		}
		return record.Get("opened")
	}
	updates := func(value any) []*entity.Entity {
		return []*entity.Entity{
			entity.New().Set("opened", value), entity.New().Set("$set", entity.New().Set("opened", value)),
			entity.New().Set("opened", sampleTime).Set("$set", entity.New().Set("opened", value)),
		}
	}

	refused := []any{
		"soon", "", "5", "2026", "2026-13-01", "10000-01-01T00:00:00Z", "0000-01-01T00:00:00+05:00", "9999-12-31T23:59:59-05:00",
		0, 5, 5.0, -1e18, true, false, []byte("soon"), []byte(sampleTime), []any{sampleTime}, entity.New().Set("a", 1),
		time.Date(12000, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(-5, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(9999, 12, 31, 23, 0, 0, 0, time.FixedZone("", -3600)), uint64(math.MaxUint64),
	}
	switch client.Dialect() {
	case dialect.Postgres:
		refused = []any{
			"10000-01-01T00:00:00Z", "10000-01-01 00:00:00", "infinity", "-infinity", "Infinity", "0044-03-15 BC",
			time.Date(12000, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(-5, 1, 1, 0, 0, 0, 0, time.UTC),
		}
	case dialect.MySQL:
		refused = nil // it refuses them on its own
	}
	first, second := u.Must(create(sampleTime)), u.Must(create(sampleTime))
	for _, value := range refused {
		_, err := create(value)
		assertRefused(t, err, "opened", value)
		for _, data := range updates(value) {
			for _, predicate := range []*db.Predicate{db.EQ("id", first), db.In("id", []any{first, second})} {
				_, err := model.Mutation().Where(predicate).Update(h.Ctx(), data)
				assertRefused(t, err, "opened", data)
			}
		}
		assert.Equal(t, []any{sampleTime, sampleTime}, []any{stored(first), stored(second)}, value)
	}
	_, err := model.Create(h.Ctx(), entity.New().Set("title", "time").Set(entity.FieldCreatedAt, "soon"))
	if isSQLite {
		assertRefused(t, err, entity.FieldCreatedAt)
	} else {
		assert.Error(t, err)
	}

	at := u.Must(time.Parse(time.RFC3339, sampleTime))
	accepted := map[string][]any{
		sampleTime: {
			sampleTime, "2026-01-02T10:04:05+07:00", "2026-01-02 03:04:05", "2026-01-02T03:04:05", at, &at,
			at.In(time.FixedZone("", 3600)), sql.NullTime{Time: at, Valid: true},
		},
		"2026-01-02T00:00:00Z": {"2026-01-02"},
		"2026-01-02T03:04:00Z": {"2026-01-02 03:04"},
		"":                     {nil, sql.NullTime{}, (*time.Time)(nil)},
	}
	if isSQLite {
		// Only SQLite stores numbers. They are seconds or parts of them, and small ones are days.
		accepted[sampleTime] = append(accepted[sampleTime], 1767323045, 1767323045.0, "1767323045", 1767323045000.0)
		accepted["2000-01-01T12:30:00Z"] = []any{"12:30"}
		accepted["2000-01-01T12:00:00Z"] = []any{2451545.0}
		accepted["0000-01-01T00:00:00Z"] = []any{"0000-01-01T00:00:00Z", -62167219200}
		accepted["9999-12-31T23:59:59Z"] = []any{"9999-12-31T23:59:59Z", 253402300799}
	}
	if client.Dialect() == dialect.Postgres {
		accepted[sampleTime] = append(accepted[sampleTime], "January 2, 2026 03:04:05 UTC", "20260102T030405Z")
		accepted["0001-06-01T00:00:00Z"] = []any{"0001-06-01T00:00:00Z", "0001-06-01 00:00:00+00"}
		accepted["9999-06-01T00:00:00Z"] = []any{"9999-06-01T00:00:00Z"}
	}
	for want, values := range accepted {
		for _, value := range values {
			msg := fmt.Sprintf("%v (%T)", value, value)
			id, err := create(value)
			require.NoError(t, err, msg)
			ids := []any{id}
			for _, data := range updates(value) {
				ids = append(ids, u.Must(create("2020-01-01T00:00:00Z")))
				_, err := model.Mutation().Where(db.EQ("id", ids[len(ids)-1])).Update(h.Ctx(), data)
				require.NoError(t, err, msg)
			}
			for _, id := range ids {
				if want == "" {
					assert.Nil(t, stored(id), msg)
				} else {
					assert.Equal(t, want, stored(id), msg)
				}
			}
		}
	}

	id := u.Must(create(sampleTime))
	_, err = model.Mutation().Where(db.EQ("id", id)).
		Update(h.Ctx(), entity.New().Set("$clear", entity.New().Set("opened", "soon")))
	require.NoError(t, err)
	assert.Nil(t, stored(id))
	if isSQLite {
		id := u.Must(create(sql.Expr("datetime('" + sampleTime + "')")))
		assert.Equal(t, sampleTime, stored(id))
	}
}
