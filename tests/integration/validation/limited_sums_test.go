package validation

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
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
		{"done", true, -1000, nil}, {"done", true, -999, nil}, {"done", true, -995, nil}, {"done", true, -900, nil}, {"done", true, -1127, nil},
		{"done", true, -873, nil}, {"done", true, 1e300, nil}, {"done", true, -1e300, nil},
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

// Without the strict mode, MySQL stores another value instead of an error.
func TestLimitedSumsWithoutStrictMode(t *testing.T) {
	for _, config := range h.MysqlConfigs {
		t.Run(config.Name, func(t *testing.T) {
			client := h.NewMySQLClient(t, config, newBuilder(t), migrations(t)).C
			// The mode belongs to the connection of the transaction.
			tx := u.Must(client.Tx(h.Ctx()))
			defer func() {
				_, _ = tx.Exec(h.Ctx(), "SET SESSION sql_mode = DEFAULT")
				_ = tx.Rollback()
			}()
			u.Must(tx.Exec(h.Ctx(), "SET SESSION sql_mode = ''"))
			model := u.Must(tx.Model("item"))
			for _, test := range []struct {
				field         string
				start, amount any
				isRefused     bool
			}{
				{"done", true, 1, true}, {"done", false, -1, true}, {"done", true, 100, true}, {"done", true, -999, true}, {"done", true, -1000, true},
				{"done", true, -1, false}, {"done", nil, 1, false},
				{"part", 3e38, 3e38, true}, {"part", 1.5, 1.5, false}, {"ratio", 1.7e308, 1.7e308, true}, {"ratio", 1.5, 1.5, false},
			} {
				msg := fmt.Sprintf("%s %v + %v", test.field, test.start, test.amount)
				id := u.Must(model.Create(h.Ctx(), entity.New().Set("title", "sums").Set(test.field, test.start)))
				read := func() any { return u.Must(model.Query(db.EQ("id", id)).First(h.Ctx())).Get(test.field) }
				before := read()
				_, err := model.Mutation().Where(db.EQ("id", id)).
					Update(h.Ctx(), entity.New().Set("$add", entity.New().Set(test.field, test.amount)))
				if test.isRefused {
					assertRefused(t, err, test.field, msg)
					assert.Equal(t, before, read(), msg)
				} else {
					assert.NoError(t, err, msg)
					assert.NotEqual(t, before, read(), msg)
				}
			}
		})
	}
}

// MySQL names the table and the column in its error.
func TestErrorOfSumsNamesTheField(t *testing.T) {
	newHits := func() *schema.Builder {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "hit.json"), []byte(`{"name": "hit", "namespace": "hits", "label_field": "title", "fields": [
			{"type": "string", "name": "title", "label": "Title"}, {"type": "int64", "name": "hits", "label": "Hits", "optional": true},
			{"type": "int64", "name": "total", "label": "Total", "optional": true}, {"type": "bool", "name": "done", "label": "Done", "optional": true},
			{"type": "int8", "name": "small", "label": "Small", "optional": true}, {"type": "float32", "name": "part", "label": "Part", "optional": true}]}`), 0o600))
		return u.Must(schema.NewBuilderFromDir(dir))
	}
	start := map[string]any{"hits": int64(math.MaxInt64), "total": int64(math.MaxInt64), "done": true, "small": 127, "part": 3e38}
	for _, config := range h.MysqlConfigs {
		t.Run(config.Name, func(t *testing.T) {
			model := u.Must(h.NewMySQLClient(t, config, newHits(), migrations(t)).C.Model("hit"))
			for field, value := range start {
				id := u.Must(model.Create(h.Ctx(), entity.New().Set("title", "a").Set(field, value)))
				add := entity.New()
				for other := range start {
					add.Set(other, u.If[any](other == "done" || other == field, 1, 0))
				}
				if field == "part" {
					add.Set(field, 3e38)
				}
				if field != "done" {
					add.Set("done", 1)
				}
				_, err := model.Mutation().Where(db.EQ("id", id)).Update(h.Ctx(), entity.New().Set("$add", add))
				assertRefused(t, err, field)
				var data *schema.ValidationError
				require.ErrorAs(t, schema.AsValidationError(err), &data)
				assert.Len(t, data.Fields, 1, field)
			}
		})
	}
}
