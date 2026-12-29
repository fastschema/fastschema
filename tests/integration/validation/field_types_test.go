package validation

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	u "github.com/fastschema/fastschema/pkg/utils"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	infinity   = "Infinity"
	digitsUUID = "12345678901234567890123456789012"
	otherSpace = "\u00a0" // the databases do not ignore it
)

type textUUID string

type valuerUUID struct{ text any }

func (v valuerUUID) Value() (driver.Value, error) { return v.text, nil }

// typeValues has the values that a database would store for a field, but not return as its
// type, and the ones that it stores and returns.
type typeValues struct {
	refused  []any
	accepted map[any][]any
}

func fieldTypeValues(client h.DBClient) map[string]typeValues {
	id := uuid.MustParse(sampleUUID)
	inf := math.Inf(1)
	bools := typeValues{accepted: map[any][]any{true: {true, "1", json.Number("1")}, false: {false, "0"}, nil: {nil}}}
	floats := typeValues{
		refused:  []any{inf, -inf, math.NaN(), float32(inf), infinity, "-inf", "NaN", "1e400", json.Number("-1e400")},
		accepted: map[any][]any{1.5: {1.5, "1.5", " 1.5 ", float32(1.5), []byte("1.5")}, 1000.0: {"1e3", 1000}, math.MaxFloat64: {math.MaxFloat64}, nil: {nil}},
	}
	parts := typeValues{
		refused:  []any{3.5e38, -3.5e38, 1e300, "1e300", inf, infinity},
		accepted: map[any][]any{float32(1.5): {1.5, "1.5"}, float32(math.MaxFloat32): {3.4028235e38, "3.4028235e38"}, float32(0): {1e-300}, nil: {nil}},
	}
	tokens := typeValues{accepted: map[any][]any{
		id: {
			id, &id, sampleUUID, strings.ToUpper(sampleUUID), strings.ReplaceAll(sampleUUID, "-", ""),
			uuid.NullUUID{UUID: id, Valid: true},
		},
		uuid.MustParse(digitsUUID): {digitsUUID, uuid.MustParse(digitsUUID)},
		nil:                        {nil, uuid.NullUUID{}, (*uuid.UUID)(nil)},
	}}

	accept := func(values typeValues, want any, more ...any) {
		values.accepted[want] = append(values.accepted[want], more...)
	}
	switch client.C.Dialect() {
	case dialect.SQLite:
		bools.refused = []any{math.Copysign(0, -1), "-0.0", "-0e1", otherSpace + "1", 5, 5.0, -1, 0.5, "abc", "", "yes", "2", "0.5", " true", []byte("2"), time.Unix(0, 0), []any{1}}
		accept(bools, true, 1, 1.0, "true", "T", "1.0", " 1 ", []byte("true"))
		accept(bools, false, 0, "false", "-0")
		accept(bools, nil, []byte(nil))
		accept(floats, nil, []byte(nil))
		parts.refused = append(parts.refused, otherSpace+"1")
		floats.refused = append(floats.refused, otherSpace+"1", "+nan", "abc", "", "0x10", "1.5abc", " inf ", []byte(" 1.5"), time.Unix(0, 0), []any{1}, entity.New().Set("a", 1))
		accept(floats, 1.0, true)
		accept(floats, 16.0, "0x1p4")
		tokens.refused = []any{"abc", " " + sampleUUID, 5, 5.0, true, []byte("abc"), "0x550e8400e29b41d4a716446655440001", []any{1}}
		accept(tokens, id, "{"+sampleUUID+"}", "urn:uuid:"+sampleUUID, id[:], []byte(sampleUUID))
		accept(tokens, uuid.Nil, "")
	case dialect.MySQL:
		// The column of a boolean is an integer, and MySQL rounds the number.
		bools.refused = []any{5, 5.0, -1, 1.5, "2", "1.5", "-0.5", []byte("2")}
		accept(bools, true, 1, 1.0, "1.0", " 1 ", 1.4, "0.5")
		accept(bools, false, 0, 0.5, "0.4", -0.4)
		accept(floats, 1.0, true)
		accept(floats, 1.8446744073709552e19, uint64(math.MaxUint64))
		tokens.refused = []any{uint64(math.MaxUint64), uint64(1 << 63), "abc", 5, 5.0, true, []byte("abc"), "0x550e8400e29b41d4a716446655440001"}
		accept(tokens, id, []byte(sampleUUID))
		if strings.HasPrefix(client.Name, "mysql") {
			accept(tokens, uuid.Nil, "")
			accept(tokens, id, sampleUUID+" ", sampleUUID+"\n", sampleUUID+" \r\n")
			tokens.refused = append(tokens.refused, "550e8400e29b41d4a716446655440001\n", "\n")
		}
	case dialect.Postgres:
		floats.refused = append(floats.refused, "+nan", " -NaN ")
		parts.refused = append(parts.refused, "-nan")
		accept(bools, true, "yes", "on", " true ")
		accept(bools, false, "off")
		accept(floats, 16.0, "0x10", "0x1p4")
		accept(tokens, id, "{"+sampleUUID+"}", id[:], [16]byte(id))
	}
	loose := "550e8400e29b-41d4a716-446655440001"
	accept(tokens, id, loose, textUUID(loose), valuerUUID{loose})
	if client.C.Dialect() != dialect.Postgres { // bytes are not a text there
		accept(tokens, id, []byte(loose), valuerUUID{[]byte(loose)})
	}

	return map[string]typeValues{"done": bools, "ratio": floats, "part": parts, "token": tokens}
}

func testFieldTypes(t *testing.T, client h.DBClient) {
	// One transaction is much faster. PostgreSQL ends it if a statement fails, so this also
	// shows that the values are refused before that.
	tx := u.Must(client.C.Tx(h.Ctx()))
	defer func() { _ = tx.Rollback() }()
	model := u.Must(tx.Model("item"))
	create := func(field string, value any) (any, error) {
		return model.Create(h.Ctx(), entity.New().Set("title", "type").Set(field, value))
	}
	stored := func(id any, field string) any {
		record := u.Must(model.Query(db.EQ("id", id)).First(h.Ctx()))
		_, err := record.ToJSON()
		require.NoError(t, err)
		return record.Get(field)
	}

	for field, values := range fieldTypeValues(client) {
		first, second := u.Must(create(field, nil)), u.Must(create(field, nil))
		for _, value := range values.refused {
			_, err := create(field, value)
			assertRefused(t, err, field, fmt.Sprintf("%s %v (%T)", field, value, value))
			for _, data := range []*entity.Entity{
				entity.New().Set(field, value), entity.New().Set("$set", entity.New().Set(field, value)),
			} {
				for _, predicate := range []*db.Predicate{db.EQ("id", first), db.In("id", []any{first, second})} {
					_, err := model.Mutation().Where(predicate).Update(h.Ctx(), data)
					assertRefused(t, err, field, fmt.Sprintf("%s %v (%T)", field, value, value))
				}
			}
		}
		assert.Nil(t, stored(first, field), field)
		assert.Nil(t, stored(second, field), field)

		for want, accepted := range values.accepted {
			for _, value := range accepted {
				msg := fmt.Sprintf("%s %v (%T)", field, value, value)
				id, err := create(field, value)
				if !assert.NoError(t, err, msg) {
					continue
				}
				assert.Equal(t, want, stored(id, field), msg)
				for _, data := range []*entity.Entity{
					entity.New().Set(field, value), entity.New().Set("$set", entity.New().Set(field, value)),
				} {
					id := u.Must(create(field, nil))
					_, err := model.Mutation().Where(db.EQ("id", id)).Update(h.Ctx(), data)
					assert.NoError(t, err, msg)
					assert.Equal(t, want, stored(id, field), msg)
				}
			}
		}
		// Go code can use an expression, which only the database can read.
		id, err := create(field, sql.Expr("NULL"))
		require.NoError(t, err)
		assert.Nil(t, stored(id, field))
	}
}
