package migrations_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	toolservice "github.com/fastschema/fastschema/services/tool"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type createClient func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient

func TestGeneratedSQLite(t *testing.T) {
	testGenerated(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
		return h.NewSQLiteClient(t, "sqlite", filepath.Join(t.TempDir(), "generated.db"), migrationDir, sb)
	})
}

func TestGeneratedMySQL(t *testing.T) {
	for _, cfg := range h.MysqlConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testGenerated(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewMySQLClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

func TestGeneratedPostgres(t *testing.T) {
	for _, cfg := range h.PostgresConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testGenerated(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewPostgresClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

// shopBuilder has the schemas shop and item, which refers to a shop.
func shopBuilder(t *testing.T, priceType, extraItemField string) *schema.Builder {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"shop": `{
			"name": "shop", "namespace": "shops", "label_field": "name",
			"fields": [
				{"type": "string", "name": "name", "label": "Name"},
				{"type": "relation", "name": "items", "label": "Items", "optional": true,
					"relation": {"schema": "item", "field": "shop", "type": "o2m", "owner": true}}
			]
		}`,
		"item": fmt.Sprintf(`{
			"name": "item", "namespace": "items", "label_field": "name",
			"fields": [
				{"type": "string", "name": "name", "label": "Name"},
				{"type": %q, "name": "price", "label": "Price", "optional": true},
				%s
				{"type": "relation", "name": "shop", "label": "Shop", "optional": true,
					"relation": {"schema": "shop", "field": "items", "type": "o2m"}},
				{"type": "relation", "name": "labels", "label": "Labels", "optional": true,
					"relation": {"schema": "label", "field": "items", "type": "m2m", "owner": true}}
			]
		}`, priceType, extraItemField),
		"label": `{
			"name": "label", "namespace": "labels", "label_field": "name",
			"fields": [
				{"type": "string", "name": "name", "label": "Name"},
				{"type": "relation", "name": "items", "label": "Items", "optional": true,
					"relation": {"schema": "item", "field": "labels", "type": "m2m"}}
			]
		}`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".json"), []byte(content), 0o600))
	}
	return createTestSchemaBuilder(t, dir)
}

const unit = `{"type": "string", "name": "unit", "label": "Unit", "unique": true, "optional": true, "default": "a;b -- c"},`

func testGenerated(t *testing.T, create createClient) {
	// setUp creates a database with the first version of the schemas.
	setUp := func(t *testing.T) db.Client {
		client := create(t, shopBuilder(t, "int", ""), t.TempDir()).C
		t.Cleanup(func() { _ = client.Close() })
		// Its file is in another directory and may have the version of a later one.
		_, err := client.Exec(ctx(), "DELETE FROM migrations")
		require.NoError(t, err)
		return client
	}
	open := func(t *testing.T, config *db.Config, mode, dir string, sb *schema.Builder) db.Client {
		config = config.Clone()
		config.MigrationMode, config.MigrationDir, config.LogQueries = mode, dir, false
		client, err := entdbadapter.NewEntClient(config, sb)
		require.NoError(t, err)
		t.Cleanup(func() { _ = client.Close() })
		return client
	}
	count := func(client db.Client, query string) (count int) {
		require.NoError(t, client.DB().QueryRowContext(ctx(), query).Scan(&count), query)
		return count
	}
	seed := func(client db.Client) {
		insert := func(name string, data string) any {
			return utils.Must(utils.Must(client.Model(name)).CreateFromJSON(ctx(), data))
		}
		shop, label := insert("shop", `{"name": "s"}`), insert("label", `{"name": "l"}`)
		insert("item", fmt.Sprintf(`{"name": "i", "price": 5, "shop": {"id": %s}, "labels": [{"id": %s}]}`, h.ToJSONID(shop), h.ToJSONID(label)))
	}

	t.Run("missing changes", func(t *testing.T) {
		config, dir := setUp(t).Config().Clone(), t.TempDir()
		start := func(sb *schema.Builder) (db.Client, []string) {
			log, warnings := logger.CreateMockLogger(true), []string{}
			config.Logger = log
			client := open(t, config, "manual", dir, sb)
			for _, message := range log.Messages {
				if message.Type == "Warn" {
					warnings = append(warnings, message.String())
				}
			}
			return client, warnings
		}

		_, warnings := start(shopBuilder(t, "int", ""))
		assert.Empty(t, warnings, "the database has everything")

		client, warnings := start(shopBuilder(t, "int", unit))
		require.Len(t, warnings, 1)
		assert.Contains(t, warnings[0], "unit")
		assert.Contains(t, warnings[0], "migration generate")
		_, err := client.Exec(ctx(), "SELECT unit FROM items")
		require.Error(t, err, "the check does not change the database")
		assert.Empty(t, utils.Must(os.ReadDir(dir)), "the check does not write files")

		generated := logger.CreateMockLogger(true)
		client.Config().Logger = generated
		require.NoError(t, toolservice.MigrationGenerate(ctx(), client, "add_unit"))
		assert.Empty(t, generated.Messages)
		_, err = toolservice.MigrationUp(ctx(), client, 0)
		require.NoError(t, err)
		_, warnings = start(shopBuilder(t, "int", unit))
		assert.Empty(t, warnings)

		// Foreign keys that the config disables are not missing.
		for _, name := range []string{"items_labels", "items", "labels", "shops", "fastschema_managed_objects"} {
			_, err := client.Exec(ctx(), "DROP TABLE "+name)
			require.NoError(t, err)
		}
		config.DisableForeignKeys = true
		open(t, config, "auto", t.TempDir(), shopBuilder(t, "int", ""))
		_, warnings = start(shopBuilder(t, "int", ""))
		assert.Empty(t, warnings)
	})

	t.Run("manual", func(t *testing.T) {
		created := setUp(t)
		seed(created)
		config := created.Config()
		if created.Dialect() == dialect.SQLite {
			for _, statement := range []string{
				"CREATE TRIGGER on_item AFTER UPDATE ON items BEGIN UPDATE shops SET name = 'a;b'; UPDATE shops SET name = name || 'c'; END",
				"CREATE VIEW item_names AS SELECT name FROM items",
			} {
				_, err := created.Exec(ctx(), statement)
				require.NoError(t, err)
			}
		}

		dir := t.TempDir()
		client := open(t, config, "manual", dir, shopBuilder(t, "float64", unit))
		require.NoError(t, toolservice.MigrationGenerate(ctx(), client, "add_unit"))
		_, err := client.Exec(ctx(), "SELECT unit FROM items")
		require.Error(t, err, "generating does not change the database")

		applied, err := toolservice.MigrationUp(ctx(), client, 0)
		require.NoError(t, err)
		require.Len(t, applied, 1)
		assert.Equal(t, 1, count(client, "SELECT count(*) FROM items WHERE price = 5 AND shop_id IS NOT NULL AND unit IS NOT NULL"))
		assert.Equal(t, 1, count(client, "SELECT count(*) FROM items_labels"), "relations are kept")
		_, err = client.DB().ExecContext(ctx(), "INSERT INTO items (id, name, shop_id) VALUES ('00000000-0000-0000-0000-000000000001', 'x', '00000000-0000-0000-0000-000000000009')")
		assert.Error(t, err, "foreign keys are enforced again")

		if client.Dialect() == dialect.SQLite {
			_, err = client.Exec(ctx(), "UPDATE items SET name = name")
			require.NoError(t, err)
			assert.Equal(t, 1, count(client, "SELECT count(*) FROM shops, item_names WHERE shops.name = 'a;bc'"))
		}

		_, err = toolservice.MigrationNew(ctx(), client, "by hand")
		require.NoError(t, err)
		applied, err = toolservice.MigrationUp(ctx(), client, 0)
		require.NoError(t, err)
		require.Len(t, applied, 1, "it is later than the generated file")

		// The database has what the schemas declare.
		require.NoError(t, client.GenerateMigrationFiles(ctx(), "nothing"))
		_, pending, err := toolservice.MigrationStatus(ctx(), client)
		require.NoError(t, err)
		assert.Empty(t, pending)

		if client.Dialect() != dialect.SQLite { // It cannot undo a new table with the old rows.
			_, err = toolservice.MigrationDown(ctx(), client, 2)
			require.NoError(t, err)
			_, err = client.Exec(ctx(), "SELECT unit FROM items")
			assert.Error(t, err)
			assert.Equal(t, 1, count(client, "SELECT count(*) FROM items WHERE price = 5"))
		}
	})

	t.Run("a failed migration is not recorded", func(t *testing.T) {
		dir := t.TempDir()
		client := open(t, setUp(t).Config(), "manual", dir, shopBuilder(t, "int", ""))
		require.NoError(t, toolservice.WriteMigrationFiles(dir, &fs.MigrationFile{
			Version: "20250101000000", Name: "broken",
			UpSQL:   "-- comment\nCREATE TABLE kept (id int);\n-- another\nCREATE TABLE kept (id int);",
			DownSQL: "-- nothing",
		}))
		_, err := toolservice.MigrationUp(ctx(), client, 0)
		require.ErrorContains(t, err, "CREATE TABLE kept")
		_, pending, err := toolservice.MigrationStatus(ctx(), client)
		require.NoError(t, err)
		assert.Len(t, pending, 1)
	})

	t.Run("applied by the app", func(t *testing.T) {
		created := setUp(t)
		config := created.Config()

		// The files of automatic migrations are for other databases.
		dir := t.TempDir()
		client := open(t, config, "auto", dir, shopBuilder(t, "int", unit))
		files := utils.Must(toolservice.LoadMigrationFiles(dir))
		require.Len(t, files, 1)
		client, err := client.Reload(ctx(), shopBuilder(t, "float64", unit), nil, false)
		require.NoError(t, err)
		files = utils.Must(toolservice.LoadMigrationFiles(dir))
		require.Len(t, files, 2, "also within one second")
		applied, pending, err := toolservice.MigrationStatus(ctx(), client)
		require.NoError(t, err)
		assert.Len(t, applied, 2)
		assert.Empty(t, pending)

		_, err = toolservice.MigrationDown(ctx(), client, 1)
		require.ErrorContains(t, err, "applied by the app")

		// They work for another database. It may have the same name.
		require.NoError(t, client.Close())
		require.NoError(t, created.Close())
		other := open(t, setUp(t).Config(), "manual", dir, shopBuilder(t, "float64", unit))
		done, err := toolservice.MigrationUp(ctx(), other, 0)
		require.NoError(t, err)
		assert.Len(t, done, 2)
		assert.Equal(t, 0, count(other, "SELECT count(unit) FROM items"))
	})

	t.Run("from before automatic migrations were recorded", func(t *testing.T) {
		dir := t.TempDir()
		config := setUp(t).Config()
		client := open(t, config, "auto", dir, shopBuilder(t, "int", unit))
		_, err := client.Exec(ctx(), "DELETE FROM migrations")
		require.NoError(t, err)

		// It cannot be applied twice.
		client = open(t, config, "manual", dir, shopBuilder(t, "int", unit))
		_, err = client.DB().ExecContext(ctx(), "INSERT INTO items (id, name, unit) VALUES ('00000000-0000-0000-0000-000000000001', 'x', 'kg')")
		require.NoError(t, err)
		_, err = toolservice.MigrationUp(ctx(), client, 0)
		require.Error(t, err)
		assert.Equal(t, 1, count(client, "SELECT count(*) FROM items WHERE unit = 'kg'"))
		done, err := toolservice.MigrationUp(ctx(), client, 0, true)
		require.NoError(t, err)
		assert.Len(t, done, 1)

		_, err = client.Exec(ctx(), "DELETE FROM migrations")
		require.NoError(t, err)
		client = open(t, config, "auto", dir, shopBuilder(t, "int", unit))
		done, err = toolservice.MigrationUp(ctx(), client, 0)
		require.NoError(t, err)
		assert.Len(t, done, 1)
	})

	t.Run("an empty database", func(t *testing.T) {
		created := setUp(t)
		config := created.Config().Clone()
		statements := map[string][]string{
			dialect.MySQL:    {"DROP DATABASE " + config.Name, "CREATE DATABASE " + config.Name},
			dialect.Postgres: {"DROP SCHEMA public CASCADE", "CREATE SCHEMA public"},
		}[created.Dialect()]
		for _, statement := range statements {
			_, err := created.DB().ExecContext(ctx(), statement)
			require.NoError(t, err)
		}
		require.NoError(t, created.Close())
		if len(statements) == 0 {
			config.Name = filepath.Join(t.TempDir(), "empty.db")
		}

		client := open(t, config, "manual", t.TempDir(), shopBuilder(t, "int", unit))
		require.NoError(t, toolservice.MigrationGenerate(ctx(), client, "init"))
		applied, pending, err := toolservice.MigrationStatus(ctx(), client)
		require.NoError(t, err)
		assert.Empty(t, applied)
		assert.Len(t, pending, 1)

		done, err := toolservice.MigrationUp(ctx(), client, 0)
		require.NoError(t, err)
		assert.Len(t, done, 1)
		assert.Equal(t, 1, count(client, "SELECT count(*) FROM migrations"))
		assert.Equal(t, 0, count(client, "SELECT count(unit) FROM items"))
		require.NoError(t, client.GenerateMigrationFiles(ctx(), "nothing"))
		_, pending, err = toolservice.MigrationStatus(ctx(), client)
		require.NoError(t, err)
		assert.Empty(t, pending)
	})
}
