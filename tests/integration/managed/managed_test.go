package managed

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	"ariga.io/atlas/sql/mysql"
	"ariga.io/atlas/sql/postgres"
	atlas "ariga.io/atlas/sql/schema"
	"ariga.io/atlas/sql/sqlite"
	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var ctx = context.Background()

const id = "00000000-0000-0000-0000-000000000001"

type createClient func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient

func TestSQLite(t *testing.T) {
	runTests(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
		return h.NewSQLiteClient(t, "sqlite", filepath.Join(t.TempDir(), "managed.db"), migrationDir, sb)
	})
}

func TestMySQL(t *testing.T) {
	for _, cfg := range h.MysqlConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			runTests(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewMySQLClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

func TestPostgres(t *testing.T) {
	for _, cfg := range h.PostgresConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			runTests(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewPostgresClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

// item is the schema under test. The zero value is what the database is created with.
type item struct {
	table     string // default items
	nameField string // default name
	notUnique bool
	price     string // the type, default int
	note      string // the type, default string
	noNote    bool
}

func (i item) builder(t *testing.T) *schema.Builder {
	t.Helper()
	or := func(value, fallback string) string { return u.If(value == "", fallback, value) }
	note := fmt.Sprintf(`{"type": %q, "name": "note", "label": "Note", "optional": true},`, or(i.note, "string"))
	dir := t.TempDir()
	for name, content := range map[string]string{
		"owner": `{
			"name": "owner", "namespace": "owners", "label_field": "name",
			"fields": [
				{"type": "string", "name": "name", "label": "Name"},
				{"type": "relation", "name": "items", "label": "Items", "optional": true,
					"relation": {"schema": "item", "field": "owner", "type": "o2m", "owner": true}}
			]
		}`,
		"item": fmt.Sprintf(`{
			"name": "item", "namespace": %q, "label_field": %q,
			"fields": [
				{"type": "string", "name": %q, "label": "Name", "unique": %t},
				{"type": %q, "name": "price", "label": "Price", "optional": true},
				%s
				{"type": "relation", "name": "owner", "label": "Owner", "optional": true,
					"relation": {"schema": "owner", "field": "items", "type": "o2m"}}
			]
		}`, or(i.table, "items"), or(i.nameField, "name"), or(i.nameField, "name"), !i.notUnique, or(i.price, "int"), u.If(i.noNote, "", note)),
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".json"), []byte(content), 0o600))
	}
	return u.Must(schema.NewBuilderFromDir(dir))
}

type database struct {
	t      *testing.T
	config *db.Config
}

// newDatabase creates the tables of the schemas.
func newDatabase(t *testing.T, create createClient) *database {
	t.Helper()
	created := create(t, item{}.builder(t), t.TempDir()).C
	config := created.Config().Clone()
	require.NoError(t, created.Close())
	config.LogQueries = false
	return &database{t: t, config: config}
}

// open connects like an app that starts, and returns the warnings.
func (d *database) open(i item, changes ...func(*db.Config)) (db.Client, *warnings) {
	d.t.Helper()
	config, log := d.config.Clone(), logger.CreateMockLogger(true)
	config.Logger, config.MigrationDir = log, d.t.TempDir()
	for _, change := range changes {
		change(config)
	}
	client, err := entdbadapter.NewEntClient(config, i.builder(d.t))
	require.NoError(d.t, err)
	d.t.Cleanup(func() { _ = client.Close() })
	return client, &warnings{log}
}

// reload saves a schema like the API does.
func reload(t *testing.T, client db.Client, i item, changes *db.Changes) db.Client {
	t.Helper()
	reloaded, err := client.Reload(ctx, i.builder(t), changes, false)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reloaded.Close() })
	return reloaded
}

type warnings struct{ log *logger.MockLogger }

func (w *warnings) all() string {
	lines := []string{}
	for _, message := range w.log.Messages {
		if strings.EqualFold(message.Type, "warn") {
			lines = append(lines, message.String())
		}
	}
	return strings.Join(lines, "\n")
}

func table(t *testing.T, client db.Client, name string) *atlas.Table {
	t.Helper()
	open := map[string]func(atlas.ExecQuerier) (migrate.Driver, error){
		dialect.MySQL: mysql.Open, dialect.Postgres: postgres.Open, dialect.SQLite: sqlite.Open,
	}[client.Dialect()]
	inspected, err := u.Must(open(client.DB())).InspectSchema(ctx, "", &atlas.InspectOptions{Tables: []string{name}})
	require.NoError(t, err)
	found, ok := inspected.Table(name)
	require.True(t, ok, "table %s", name)
	return found
}

func columnType(t *testing.T, client db.Client, table_, column string) string {
	t.Helper()
	found, ok := table(t, client, table_).Column(column)
	require.True(t, ok, "column %s", column)
	return found.Type.Raw
}

// indexed reports if there is an index on the column alone.
func indexed(t *testing.T, client db.Client, table_, column string, unique bool) bool {
	t.Helper()
	for _, index := range table(t, client, table_).Indexes {
		if index.Unique == unique && len(index.Parts) == 1 && index.Parts[0].C != nil && index.Parts[0].C.Name == column {
			return true
		}
	}
	return false
}

func exec(t *testing.T, client db.Client, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		_, err := client.Exec(ctx, statement)
		require.NoError(t, err, statement)
	}
}

// addManual changes the table items by hand.
func addManual(t *testing.T, client db.Client) {
	t.Helper()
	id := columnType(t, client, "owners", "id")
	exec(t, client, map[string][]string{
		dialect.SQLite: {
			"ALTER TABLE items ADD COLUMN manual_owner " + id + " CONSTRAINT manual_fk REFERENCES owners (id)",
			"ALTER TABLE items ADD COLUMN manual_size integer DEFAULT 3 CONSTRAINT manual_check CHECK (manual_size > 0)",
			"CREATE INDEX manual_index ON items (price, note)",
			"CREATE INDEX manual_expression ON items (lower(note)) WHERE price > 0",
		},
		dialect.MySQL: {
			"ALTER TABLE items ADD COLUMN manual_owner " + id + u.If(strings.HasPrefix(id, "char"), " CHARACTER SET utf8mb4 COLLATE utf8mb4_bin", ""),
			"ALTER TABLE items ADD CONSTRAINT manual_fk FOREIGN KEY (manual_owner) REFERENCES owners (id)",
			"ALTER TABLE items ADD COLUMN manual_size int DEFAULT 3",
			"ALTER TABLE items ADD CONSTRAINT manual_check CHECK (manual_size > 0)",
			"CREATE INDEX manual_index ON items (price, note)",
			"ALTER TABLE items MODIFY note varchar(500) COLLATE utf8mb4_unicode_ci NULL",
		},
		dialect.Postgres: {
			"ALTER TABLE items ADD COLUMN manual_owner " + id,
			"ALTER TABLE items ADD CONSTRAINT manual_fk FOREIGN KEY (manual_owner) REFERENCES owners (id)",
			"ALTER TABLE items ADD COLUMN manual_size int DEFAULT 3",
			"ALTER TABLE items ADD CONSTRAINT manual_check CHECK (manual_size > 0)",
			"CREATE INDEX manual_index ON items (price, note)",
			"CREATE INDEX manual_expression ON items (lower(note)) WHERE price IS NOT NULL",
			"ALTER TABLE items ADD CONSTRAINT manual_unique UNIQUE (manual_size, name)",
			"ALTER TABLE items ALTER COLUMN note TYPE varchar(500)",
		},
	}[client.Dialect()]...)
}

// manual returns what is left of addManual.
func manual(t *testing.T, client db.Client, name string) []string {
	t.Helper()
	left, table := []string{}, table(t, client, name)
	for _, column := range table.Columns {
		if strings.HasPrefix(column.Name, "manual") {
			left = append(left, "column "+column.Name)
		}
		if text, ok := column.Type.Type.(*atlas.StringType); ok && text.Size == 500 {
			collation := atlas.Collation{}
			for _, attr := range column.Attrs {
				if attr, ok := attr.(*atlas.Collation); ok {
					collation = *attr
				}
			}
			left = append(left, "type of note "+collation.V)
		}
	}
	for _, index := range table.Indexes {
		if strings.HasPrefix(index.Name, "manual") && index.Name != "manual_fk" { // MySQL creates one.
			left = append(left, "index "+index.Name)
		}
	}
	for _, key := range table.ForeignKeys {
		if len(key.Columns) == 1 && key.Columns[0].Name == "manual_owner" && key.RefTable.Name == "owners" {
			left = append(left, "foreign key")
		}
	}
	for _, attr := range table.Attrs {
		if check, ok := attr.(*atlas.Check); ok && strings.Contains(check.Expr, "manual_size") {
			left = append(left, "check")
		}
	}
	return left
}

func allManual(client db.Client) []string {
	all := []string{"column manual_owner", "column manual_size", "index manual_index", "foreign key", "check"}
	switch client.Dialect() {
	case dialect.SQLite:
		return append(all, "index manual_expression")
	case dialect.MySQL:
		return append(all, "type of note utf8mb4_unicode_ci")
	default:
		return append(all, "index manual_expression", "index manual_unique", "type of note ")
	}
}

func forgetManaged(t *testing.T, client db.Client) {
	t.Helper()
	exec(t, client, "DROP TABLE fastschema_managed_objects")
}

func runTests(t *testing.T, create createClient) {
	t.Run("a restart keeps manual changes", func(t *testing.T) {
		d := newDatabase(t, create)
		client, _ := d.open(item{})
		addManual(t, client)
		require.ElementsMatch(t, allManual(client), manual(t, client, "items"))
		for range 2 {
			client, warnings := d.open(item{})
			assert.ElementsMatch(t, allManual(client), manual(t, client, "items"))
			assert.Empty(t, warnings.all(), "they were made on purpose")
		}
	})

	for _, mode := range []string{"auto", "manual"} {
		t.Run("changed schemas only change what they declared: "+mode, func(t *testing.T) {
			d := newDatabase(t, create)
			client, _ := d.open(item{}, func(c *db.Config) { c.MigrationMode = mode })
			addManual(t, client)
			exec(t, client, "INSERT INTO owners (id, name) VALUES ('"+id+"', 'o')",
				"INSERT INTO items (id, name, price, note, manual_owner, manual_size) VALUES ('"+id+"', 'a', 7, '8', '"+id+"', 5)")
			require.True(t, indexed(t, client, "items", "name", true))
			before := columnType(t, client, "items", "price")

			client = reload(t, client, item{notUnique: true, price: "string", noNote: true}, nil)
			assert.False(t, indexed(t, client, "items", "name", true), "unique is not declared anymore")
			assert.NotEqual(t, before, columnType(t, client, "items", "price"))
			assert.ElementsMatch(t, allManual(client), manual(t, client, "items"))
			var row string
			require.NoError(t, client.DB().QueryRowContext(ctx,
				"SELECT "+u.If(client.Dialect() == dialect.MySQL, "concat(price, note, manual_owner, manual_size)", "price || note || manual_owner || manual_size")+" FROM items").Scan(&row))
			assert.Equal(t, "78"+id+"5", row)

			// A field with the name of a removed field gets its own type.
			// The manual index does not allow a longer text for MySQL.
			note := u.If(client.Dialect() == dialect.MySQL, "int", "text")
			client = reload(t, client, item{price: "string", note: note}, nil)
			assert.True(t, indexed(t, client, "items", "name", true))
			assert.Contains(t, strings.ToLower(columnType(t, client, "items", "note")), note)
			assert.ElementsMatch(t, u.Filter(allManual(client), func(name string) bool {
				return !strings.HasPrefix(name, "type of note")
			}), manual(t, client, "items"))
		})
	}

	t.Run("the first start after an upgrade reports what it keeps", func(t *testing.T) {
		d := newDatabase(t, create)
		client, _ := d.open(item{})
		addManual(t, client)
		forgetManaged(t, client)

		client, warnings := d.open(item{notUnique: true})
		assert.ElementsMatch(t, allManual(client), manual(t, client, "items"))
		assert.True(t, indexed(t, client, "items", "name", true))
		all := warnings.all()
		assert.Contains(t, all, "manual_index")
		assert.Contains(t, all, "DROP INDEX")
		assert.Contains(t, all, "manual_check")
		if client.Dialect() != dialect.SQLite {
			assert.Contains(t, all, "note")
			assert.Contains(t, all, "500")
			assert.Contains(t, all, "manual_fk")
		}

		// The reported statements work and what the schemas declare is managed now.
		for _, line := range strings.Split(all, "\n") {
			if _, statement, ok := strings.Cut(strings.TrimSuffix(line, "]"), "run: "); ok {
				exec(t, client, statement)
			}
		}
		left := manual(t, client, "items")
		if client.Dialect() == dialect.SQLite { // It cannot drop a constraint.
			assert.ElementsMatch(t, []string{"column manual_owner", "column manual_size", "check", "foreign key"}, left)
		} else {
			assert.ElementsMatch(t, []string{"column manual_owner", "column manual_size"}, left)
		}
		client = reload(t, client, item{notUnique: true, price: "string"}, nil)
		assert.NotContains(t, strings.ToLower(columnType(t, client, "items", "price")), "int")

		client, warnings = d.open(item{notUnique: true, price: "string"})
		assert.Empty(t, warnings.all())
		assert.False(t, indexed(t, client, "items", "name", true))
	})

	t.Run("renames", func(t *testing.T) {
		d := newDatabase(t, create)
		client, _ := d.open(item{})
		addManual(t, client)
		client = reload(t, client, item{table: "goods", nameField: "title"}, &db.Changes{
			RenameTables: []*db.RenameItem{{Type: "table", From: "items", To: "goods"}},
			RenameFields: []*db.RenameItem{{Type: "column", From: "name", To: "title", SchemaNamespace: "items"}},
		})
		assert.ElementsMatch(t, allManual(client), manual(t, client, "goods"))
		assert.True(t, indexed(t, client, "goods", "title", true))

		client = reload(t, client, item{table: "goods", nameField: "title", notUnique: true, price: "string"}, nil)
		assert.False(t, indexed(t, client, "goods", "title", true), "neither the old nor the new index")
		assert.NotContains(t, strings.ToLower(columnType(t, client, "goods", "price")), "int")
		assert.ElementsMatch(t, allManual(client), manual(t, client, "goods"))
	})

	t.Run("without foreign keys", func(t *testing.T) {
		d := newDatabase(t, create)
		client, _ := d.open(item{})
		addManual(t, client)
		keys := len(table(t, client, "items").ForeignKeys)
		client, _ = d.open(item{price: "string"}, func(c *db.Config) { c.DisableForeignKeys = true })
		assert.NotContains(t, strings.ToLower(columnType(t, client, "items", "price")), "int")
		assert.Len(t, table(t, client, "items").ForeignKeys, keys, "they are not touched")
		assert.ElementsMatch(t, allManual(client), manual(t, client, "items"))
	})

	t.Run("drop unmanaged", func(t *testing.T) {
		d := newDatabase(t, create)
		client, _ := d.open(item{})
		addManual(t, client)
		client, warnings := d.open(item{}, func(c *db.Config) { c.MigrationDropUnmanaged = true })
		assert.ElementsMatch(t, []string{"column manual_owner", "column manual_size"}, manual(t, client, "items"))
		assert.Empty(t, warnings.all())
	})

	t.Run("generated files", func(t *testing.T) {
		d := newDatabase(t, create)
		client, _ := d.open(item{})
		addManual(t, client)
		generate := func() string {
			dir := t.TempDir()
			client, _ := d.open(item{notUnique: true, price: "string"}, func(c *db.Config) {
				c.MigrationMode, c.MigrationDir = "manual", dir
			})
			require.NoError(t, client.GenerateMigrationFiles(ctx, "test"))
			assert.True(t, indexed(t, client, "items", "name", true), "nothing is applied")
			files := u.Must(filepath.Glob(filepath.Join(dir, "*.up.sql")))
			require.Len(t, files, 1)
			return string(u.Must(os.ReadFile(files[0])))
		}
		first := generate()
		assert.Contains(t, first, "price")
		assert.Contains(t, first, "name")
		if client.Dialect() != dialect.SQLite { // It creates a new table with them.
			assert.NotContains(t, first, "manual")
		}
		assert.Equal(t, first, generate(), "the file was not applied, so nothing changed")
	})

	t.Run("a role that cannot change tables", func(t *testing.T) {
		d := newDatabase(t, create)
		client, _ := d.open(item{})
		statements := map[string][]string{
			dialect.MySQL: {
				"DROP USER IF EXISTS fastschema_reader", "CREATE USER fastschema_reader IDENTIFIED BY '123'",
				"GRANT SELECT, INSERT, UPDATE, DELETE ON " + d.config.Name + ".* TO fastschema_reader",
			},
			dialect.Postgres: {
				"DROP ROLE IF EXISTS fastschema_reader", "CREATE ROLE fastschema_reader LOGIN PASSWORD '123'",
				"REVOKE CREATE ON SCHEMA public FROM PUBLIC",
				"GRANT SELECT, INSERT, UPDATE, DELETE ON items, owners TO fastschema_reader",
			},
		}[client.Dialect()]
		if statements == nil {
			t.Skip("no roles")
		}
		addManual(t, client)
		exec(t, client, statements...)
		t.Cleanup(func() {
			if client.Dialect() == dialect.Postgres {
				exec(t, client, "DROP OWNED BY fastschema_reader", "DROP ROLE fastschema_reader")
			} else {
				exec(t, client, "DROP USER fastschema_reader")
			}
		})
		reader := func(c *db.Config) { c.User, c.Pass = "fastschema_reader", "123" }

		_, warnings := d.open(item{}, reader)
		if client.Dialect() == dialect.Postgres {
			assert.Contains(t, warnings.all(), "fastschema_managed_objects", "it may not use the table")
		} else {
			assert.Empty(t, warnings.all())
		}
		forgetManaged(t, client)
		readerClient, warnings := d.open(item{}, reader)
		assert.Contains(t, warnings.all(), "cannot write fastschema_managed_objects")
		assert.ElementsMatch(t, allManual(readerClient), manual(t, readerClient, "items"))
	})
}
