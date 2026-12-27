package validation

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBulkMySQL(t *testing.T) {
	runBulkTests(t, u.Map(h.MysqlConfigs, func(config h.DBConfig) h.DBClient {
		return h.NewMySQLClient(t, config, newKeyBuilder(t), migrations(t))
	}))
}

func TestBulkPostgres(t *testing.T) {
	runBulkTests(t, u.Map(h.PostgresConfigs, func(config h.DBConfig) h.DBClient {
		return h.NewPostgresClient(t, config, newKeyBuilder(t), migrations(t))
	}))
}

func TestBulkSQLite(t *testing.T) {
	file := filepath.Join(t.TempDir(), "test.db")
	runBulkTests(t, []h.DBClient{h.NewSQLiteClient(t, "sqlite", file, migrations(t), newKeyBuilder(t))})
}

func runBulkTests(t *testing.T, clients []h.DBClient) {
	for _, client := range clients {
		if client.C.Dialect() != dialect.SQLite {
			t.Run(client.Name+"/late record", func(t *testing.T) { testLateRecord(t, client.C) })
			_, err := client.C.Exec(h.Ctx(), "DELETE FROM numbers")
			require.NoError(t, err)
		}
		t.Run(client.Name+"/keys", func(t *testing.T) { testKeys(t, client.C) })
		if client.C.Dialect() == dialect.MySQL {
			t.Run(client.Name+"/large keys", func(t *testing.T) { testLargeKeys(t, client.C) })
		}
	}
}

// newKeyBuilder returns schemas that only differ in the type of the primary key.
func newKeyBuilder(t *testing.T) *schema.Builder {
	t.Helper()
	dir := t.TempDir()
	for name, key := range map[string]string{
		"number": `{"type": "uint64", "name": "id", "label": "ID", "db": {"key": "PRI", "increment": true}}`,
		"signed": `{"type": "int64", "name": "id", "label": "ID", "db": {"key": "PRI", "increment": true}}`,
		"text":   `{"type": "string", "name": "id", "label": "ID", "db": {"key": "PRI"}}`,
		"uuid":   `{"type": "uuid", "name": "id", "label": "ID", "db": {"key": "PRI"}}`,
	} {
		content := fmt.Sprintf(`{"name": "%[1]s", "namespace": "%[1]ss", "label_field": "title", "fields": [%[2]s,
			{"type": "string", "name": "title", "label": "Title"},
			{"type": "int64", "name": "stock", "label": "Stock", "optional": true, "validation": {"max": 100}}
		]}`, name, key)
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".json"), []byte(content), 0o600))
	}
	return u.Must(schema.NewBuilderFromDir(dir))
}

func addStock(client db.Client, name string, amount int, predicates ...*db.Predicate) (int, error) {
	return u.Must(client.Model(name)).Mutation().Where(predicates...).
		Update(h.Ctx(), entity.New().Set("$add", entity.New().Set("stock", amount)))
}

func testKeys(t *testing.T, client db.Client) {
	for name, key := range map[string]string{
		"number": "%d",
		"text":   "'Key %d''s'",
		"uuid":   "'550e8400-e29b-41d4-a716-%012d'",
	} {
		t.Run(name, func(t *testing.T) {
			rows := make([]string, 2100)
			for i := range rows {
				rows[i] = fmt.Sprintf("("+key+", 'a', 1)", i+1)
			}
			rows[0] = strings.Replace(rows[0], "'a'", "'b'", 1)
			_, err := client.Exec(h.Ctx(), "INSERT INTO "+name+"s (id, title, stock) VALUES "+strings.Join(rows, ", "))
			require.NoError(t, err)
			count := func(stock int) int {
				return u.Must(u.Must(client.Model(name)).Query(db.EQ("stock", stock)).Count(h.Ctx(), nil))
			}

			affected, err := addStock(client, name, 4, db.EQ("title", "a"))
			assert.NoError(t, err)
			assert.Equal(t, []int{2099, 2099, 1}, []int{affected, count(5), count(1)})

			affected, err = addStock(client, name, 95)
			assert.NoError(t, err)
			assert.Equal(t, []int{2100, 2099, 1}, []int{affected, count(100), count(96)})

			_, err = addStock(client, name, 1)
			assert.NotNil(t, schema.AsValidationError(err))
			assert.Equal(t, 1, count(96))

			affected, err = addStock(client, name, 1, db.EQ("title", "unknown"))
			assert.NoError(t, err)
			assert.Zero(t, affected)
		})
	}
}

// The driver returns keys above 2^63 as bytes. The neighbors are equal to them as floats.
func testLargeKeys(t *testing.T, client db.Client) {
	for name, keys := range map[string][]any{
		"number": {uint64(18446744073709551613), uint64(18446744073709551614), uint64(9223372036854775808), uint64(5000)},
		"signed": {int64(-9223372036854775808), int64(-9223372036854775807), int64(9223372036854775807), int64(5000)},
	} {
		t.Run(name, func(t *testing.T) {
			model := u.Must(client.Model(name))
			for i, key := range keys {
				_, err := client.Exec(h.Ctx(), fmt.Sprintf("INSERT INTO %ss (id, title, stock) VALUES (%d, 'large %d', 1)", name, key, i))
				require.NoError(t, err)
			}
			for i, key := range keys {
				affected, err := addStock(client, name, 10, db.EQ("title", fmt.Sprintf("large %d", i)))
				assert.NoError(t, err)
				assert.Equal(t, 1, affected)
				record, err := model.Query(db.EQ("title", fmt.Sprintf("large %d", i))).First(h.Ctx())
				require.NoError(t, err)
				assert.EqualValues(t, []any{key, int64(11)}, []any{record.Get("id"), record.Get("stock")})
				assert.Equal(t, i+1, u.Must(model.Query(db.EQ("stock", 11), db.Like("title", "large%")).Count(h.Ctx(), nil)))
			}

			affected, err := addStock(client, name, 89, db.Like("title", "large%"))
			assert.NoError(t, err)
			assert.Equal(t, len(keys), affected)
			_, err = addStock(client, name, 1, db.EQ("title", "large 0"))
			assert.NotNil(t, schema.AsValidationError(err))
		})
	}
}

// A record that starts to match while the update waits for a lock is not checked, so
// it must not be changed.
func testLateRecord(t *testing.T, client db.Client) {
	model := u.Must(client.Model("number"))
	create := func(stock int) any {
		return u.Must(model.Create(h.Ctx(), entity.New().Set("title", "late").Set("stock", stock)))
	}
	create(1)
	locked := create(1)

	tx := u.Must(client.Tx(h.Ctx()))
	_, err := u.Must(tx.Model("number")).Mutation().Where(db.EQ("id", locked)).
		Update(h.Ctx(), entity.New().Set("stock", 2))
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		_, err := addStock(client, "number", 5, db.EQ("title", "late"))
		done <- err
	}()
	time.Sleep(time.Second)
	create(98)
	require.NoError(t, tx.Commit())

	err = <-done
	if err != nil {
		assert.NotNil(t, schema.AsValidationError(err), "%v", err)
	}
	assert.Zero(t, u.Must(model.Query(db.GT("stock", 100)).Count(h.Ctx(), nil)))
}
