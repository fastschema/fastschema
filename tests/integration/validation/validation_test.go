package validation

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

const itemSchema = `{"name": "item", "namespace": "items", "label_field": "title", "fields": [
	{"type": "uint64", "name": "id", "label": "ID", "db": {"key": "PRI", "increment": true}},
	{"type": "string", "name": "title", "label": "Title", "validation": {"max_length": 5}},
	{"type": "uint64", "name": "stock", "label": "Stock", "optional": true, "validation": {"min": 0, "max": 9223372036854775807}},
	{"type": "int64", "name": "balance", "label": "Balance", "optional": true, "validation": {"min": -10}},
	{"type": "float32", "name": "weight", "label": "Weight", "optional": true, "validation": {"max": 0.3}},
	{"type": "float64", "name": "price", "label": "Price", "optional": true, "validation": {"max": 0.8}},
	{"type": "int64", "name": "points", "label": "Points", "optional": true, "validation": {"min": 0, "max": 100}},
	{"type": "int64", "name": "big", "label": "Big", "optional": true, "validation": {"max": 9007199254740992}},
	{"type": "string", "name": "code", "label": "Code", "optional": true, "size": 5},
	{"type": "int64", "name": "count", "label": "Count", "optional": true},
	{"type": "uint64", "name": "total", "label": "Total", "optional": true},
	{"type": "uint", "name": "visits", "label": "Visits", "optional": true},
	{"type": "int32", "name": "medium", "label": "Medium", "optional": true},
	{"type": "int8", "name": "small", "label": "Small", "optional": true},
	{"type": "time", "name": "opened", "label": "Opened", "optional": true},
	{"type": "uuid", "name": "token", "label": "Token", "optional": true},
	{"type": "bool", "name": "done", "label": "Done", "optional": true},
	{"type": "float64", "name": "ratio", "label": "Ratio", "optional": true},
	{"type": "float32", "name": "part", "label": "Part", "optional": true},
	{"type": "string", "name": "secret", "label": "Secret", "optional": true,
		"setter": "$args.Exist && $args.Value != '' ? 'hash of ' + $args.Value : $undefined"}
]}`

func newBuilder(t *testing.T, _ string) *schema.Builder {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "item.json"), []byte(itemSchema), 0o600))
	return u.Must(schema.NewBuilderFromDir(dir))
}

func migrations(t *testing.T) string {
	t.Helper()
	return h.EnsureMigrationDir(filepath.ToSlash(t.TempDir()), "validation/data/migrations")
}

type newSchemas func(t *testing.T, dialectName string) *schema.Builder

// onAllDatabases runs the test with SQLite and all servers at the same time: the values that a
// server accepts and the errors that it has can depend on its version. All tests of the package
// use the same name for the database, so two of them must not run at the same time.
func onAllDatabases(t *testing.T, schemas newSchemas, test func(t *testing.T, client h.DBClient)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		test(t, h.NewSQLiteClient(t, "sqlite", filepath.Join(t.TempDir(), "test.db"), migrations(t), schemas(t, dialect.SQLite)))
	})
	h.OnServers(t, slices.Concat(h.MysqlConfigs, h.PostgresConfigs), func(t *testing.T, server h.DBConfig) {
		dialectName := u.If(h.IsMySQLFamily(server.Name), dialect.MySQL, dialect.Postgres)
		test(t, h.NewClient(t, server, schemas(t, dialectName), migrations(t)))
	})
}

func TestValues(t *testing.T) {
	onAllDatabases(t, newBuilder, func(t *testing.T, client h.DBClient) {
		t.Run("sums", func(t *testing.T) { testSums(t, client.C) })
		t.Run("concurrent sums", func(t *testing.T) { testConcurrentSums(t, client.C) })
		t.Run("combined operations", func(t *testing.T) { testCombinedOperations(t, client.C) })
		t.Run("large numbers as text", func(t *testing.T) { testLargeNumbers(t, client.C) })
		t.Run("float32 values", func(t *testing.T) { testFloat32Values(t, client.C) })
		t.Run("size", func(t *testing.T) { testSize(t, client.C) })
		t.Run("setters", func(t *testing.T) { testSetters(t, client.C) })
		t.Run("integers", func(t *testing.T) { testIntegers(t, client.C) })
		t.Run("exact sums", func(t *testing.T) { testExactSums(t, client.C) })
		t.Run("integer limits", func(t *testing.T) { testIntegerLimits(t, client.C) })
		t.Run("unsigned sums", func(t *testing.T) { testUnsignedSums(t, client.C) })
		t.Run("amounts", func(t *testing.T) { testAmounts(t, client.C) })
		t.Run("times", func(t *testing.T) { testTimes(t, client.C) })
		t.Run("field types", func(t *testing.T) { testFieldTypes(t, client) })
		t.Run("limited sums", func(t *testing.T) { testLimitedSums(t, client) })
	})
}

func add(t *testing.T, client db.Client, id any, changes string) error {
	t.Helper()
	data := u.Must(entity.NewEntityFromJSON(changes))
	_, err := u.Must(client.Model("item")).Mutation().Where(db.EQ("id", id)).Update(h.Ctx(), data)
	return err
}

func testSums(t *testing.T, client db.Client) {
	model := u.Must(client.Model("item"))
	id := u.Must(model.CreateFromJSON(h.Ctx(),
		`{"title": "Shirt", "stock": 9223372036854775800, "weight": 0.1, "price": 0.1}`))

	for changes, broken := range map[string]string{
		`{"$add": {"stock": 8}}`:                        "stock:max",
		`{"$add": {"balance": -11}}`:                    "balance:min",
		`{"$add": {"weight": 0.21}}`:                    "weight:max",
		`{"$add": {"price": 0.71}}`:                     "price:max",
		`{"title": "Too long", "$add": {"price": 0.8}}`: "title:max_length price:max",
	} {
		invalid := schema.AsValidationError(add(t, client, id, changes))
		if assert.NotNil(t, invalid, changes) {
			fields := invalid.Data.(*schema.ValidationError).Fields
			assert.Equal(t, broken, strings.Join(u.Map(fields, func(f *schema.InvalidField) string {
				return f.Field + ":" + f.Rule
			}), " "))
		}
	}

	assert.NoError(t, add(t, client, id, `{"$add": {"balance": -10, "weight": 0.2, "price": 0.7}}`))
	_, err := model.Mutation().Where(db.EQ("id", id)).
		Update(h.Ctx(), entity.New().Set("$add", entity.New().Set("stock", int64(7))))
	assert.NoError(t, err)
	record := u.Must(model.Query(db.EQ("id", id)).First(h.Ctx()))
	assert.Equal(t, "Shirt", record.Get("title"))
	assert.Equal(t, uint64(9223372036854775807), record.Get("stock"))
	assert.Equal(t, int64(-10), record.Get("balance"))
	assert.InDelta(t, 0.8, record.Get("price"), 1e-9)

	id = u.Must(model.CreateFromJSON(h.Ctx(), `{"title": "Shirt", "stock": 2}`))
	assert.NotNil(t, schema.AsValidationError(add(t, client, id, `{"$add": {"stock": -3}}`)))
}

func testConcurrentSums(t *testing.T, client db.Client) {
	model := u.Must(client.Model("item"))
	id := u.Must(model.CreateFromJSON(h.Ctx(), `{"title": "Shirt", "stock": 20}`))

	var wg sync.WaitGroup
	errs := make([]error, 20)
	for i := range errs {
		wg.Go(func() { errs[i] = add(t, client, id, `{"$add": {"stock": -3}}`) })
	}
	wg.Wait()

	refused := u.Filter(errs, func(err error) bool { return schema.AsValidationError(err) != nil })
	assert.Len(t, refused, 14)
	assert.Equal(t, uint64(2), u.Must(model.Query(db.EQ("id", id)).First(h.Ctx())).Get("stock"))
}

// The databases store the float64 of a float32, which has other digits.
func testFloat32Values(t *testing.T, client db.Client) {
	model := u.Must(client.Model("item"))
	_, err := model.Create(h.Ctx(), entity.New().Set("title", "Shirt").Set("price", float32(0.8)))
	assert.ErrorContains(t, err, "Price must be at most 0.8")
	id := u.Must(model.Create(h.Ctx(), entity.New().Set("title", "Shirt").Set("price", 0.7).Set("weight", float32(0.3))))
	_, err = model.Mutation().Where(db.EQ("id", id)).
		Update(h.Ctx(), entity.New().Set("$add", entity.New().Set("price", float32(0.1))))
	assert.ErrorContains(t, err, "Price must be at most 0.8")
	assert.Zero(t, u.Must(model.Query(db.GT("price", 0.8)).Count(h.Ctx(), nil)))
}

// The size of a field is up to the database, only the rules are the same everywhere.
func testSize(t *testing.T, client db.Client) {
	_, err := u.Must(client.Model("item")).CreateFromJSON(h.Ctx(), `{"title": "Shirt", "code": "12345678901234567890"}`)
	assert.Nil(t, schema.AsValidationError(err))
	if client.Dialect() == dialect.MySQL {
		assert.ErrorContains(t, err, "Data too long")
	} else {
		assert.NoError(t, err)
	}
}
