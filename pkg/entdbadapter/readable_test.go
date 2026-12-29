package entdbadapter

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The years at both ends depend on the time zone of the server.
func TestIsReadableTimeOfPostgres(t *testing.T) {
	local := time.Local
	defer func() { time.Local = local }()
	field := &schema.Field{Name: "at", Type: schema.TypeTime}
	last, first, lastWithZone := "9999-12-31T23:59:59Z", "0000-01-01T00:00:00Z", "9999-12-31 23:59:59 UTC"

	for offset, refused := range map[int][]string{0: {}, 7: {last, lastWithZone}, -7: {first}} {
		time.Local = time.FixedZone("", offset*3600)
		for _, value := range []string{
			first, last, lastWithZone, "9999-12-31 23:59:59", "0000-01-01 00:00:00", "9999-12-31 23:59:59.5", "2026-01-02 03:04:05 UTC", "0001-01-01 BC", "2026-01-02 03:04:05+07", "now", "epoch", "20260102", "January 2, 2026", "soon", "", "2026-1-2",
		} {
			assert.Equal(t, !slices.Contains(refused, value), isReadable(dialect.Postgres, field, value), "%d: %s", offset, value)
		}
		for _, value := range []string{
			"infinity", "-Infinity", " +infinity ", "0002-01-01 BC", "0044-03-15 12:00:00 bc", "10000-01-01", "10000-01-01T00:00:00Z", "10000-01-01 00:00:00 UTC", "99999999999999999999-01-01",
		} {
			assert.False(t, isReadable(dialect.Postgres, field, value), "%d: %s", offset, value)
		}
	}
}

// The errors of the rules come first, but the rules do not check the result of a setter.
func TestReadableValuesWithRules(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "item.json"), []byte(`{"name": "item", "namespace": "items", "label_field": "title", "fields": [
		{"type": "string", "name": "title", "label": "Title"},
		{"type": "float64", "name": "price", "label": "Price", "optional": true, "validation": {"min": 1}},
		{"type": "float64", "name": "changed", "label": "Changed", "optional": true, "validation": {"min": 1}, "setter": "$args.Value == 2.0 ? 'abc' : $args.Value"}
	]}`), 0o600))
	client := utils.Must(NewTestClient(t.TempDir(), utils.Must(schema.NewBuilderFromDir(dir))))
	model, ctx := utils.Must(client.Model("item")), context.Background()
	id := utils.Must(model.Create(ctx, entity.New().Set("title", "a").Set("price", 2.0).Set("changed", 3.0)))

	for _, test := range []struct {
		field  string
		value  any
		status int
	}{
		{"price", "abc", 422}, {"price", math.NaN(), 422}, {"price", math.Inf(-1), 422}, {"price", math.Inf(1), 400},
		{"changed", 0.5, 422}, {"changed", 2.0, 400},
	} {
		_, createErr := model.Create(ctx, entity.New().Set("title", "a").Set(test.field, test.value))
		_, updateErr := model.Mutation().Where(db.EQ("id", id)).Update(ctx, entity.New().Set(test.field, test.value))
		for _, err := range []error{createErr, updateErr} {
			invalid := schema.AsValidationError(err)
			if assert.NotNil(t, invalid, "%s %v: %v", test.field, test.value, err) {
				assert.Equal(t, test.status, invalid.Status, "%s %v", test.field, test.value)
			}
		}
	}
	for amount, status := range map[float64]int{math.NaN(): 422, math.Inf(-1): 422, math.Inf(1): 400} {
		_, err := model.Mutation().Where(db.EQ("id", id)).Update(ctx, entity.New().Set("$add", entity.New().Set("price", amount)))
		invalid := schema.AsValidationError(err)
		if assert.NotNil(t, invalid, "%v: %v", amount, err) {
			assert.Equal(t, status, invalid.Status, "%v", amount)
		}
	}
	assert.Equal(t, 1, utils.Must(model.Query().Count(ctx)))
}
