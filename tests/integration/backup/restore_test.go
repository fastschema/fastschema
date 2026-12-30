package backup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const itemJSON = `{"name": "item", "namespace": "items", "label_field": "code", "fields": [
	{"type": "string", "name": "code", "label": "Code", "unique": true},
	{"type": "uint64", "name": "number", "label": "Number", "optional": true},
	{"type": "relation", "name": "parent", "label": "Parent", "optional": true, "relation": {"type": "o2m", "schema": "item", "field": "children"}},
	{"type": "relation", "name": "children", "label": "Children", "optional": true, "relation": {"type": "o2m", "schema": "item", "field": "parent", "owner": true}}
]}`

// source returns a backup of an SQLite app after some statements.
func source(t *testing.T, statements ...string) string {
	t.Helper()
	config := configFor(appDir(t, map[string]string{"item": itemJSON}), newDatabase(t, "sqlite"), "files")
	app := start(t, config)
	conn, err := app.DB().DB().Conn(t.Context())
	require.NoError(t, err)
	defer conn.Close()
	for _, statement := range append([]string{"PRAGMA foreign_keys = off"}, statements...) {
		_, err := conn.ExecContext(t.Context(), statement)
		require.NoError(t, err, statement)
	}
	return create(t, config)
}

const (
	idA = "0191d0f0-0000-7000-8000-00000000000a"
	idB = "0191d0f0-0000-7000-8000-00000000000b"
)

func connect(t *testing.T, config db.Config) db.Client {
	t.Helper()
	builder, err := schema.NewBuilderFromSchemas("", nil)
	require.NoError(t, err)
	client, err := entdbadapter.Connect(&config, builder)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func tables(t *testing.T, config db.Config) int {
	t.Helper()
	client := connect(t, config)
	from := map[string]string{
		"sqlite3": "sqlite_master", "mysql": "INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA = DATABASE()",
		"postgres": "pg_catalog.pg_tables WHERE schemaname = CURRENT_SCHEMA()",
	}[client.Dialect()]
	return countRows(t, client, from)
}

// An error before the first change leaves the database as it was.
func TestRestoreRefuses(t *testing.T) {
	t.Parallel()
	good := source(t, "INSERT INTO items (id, code) VALUES ('"+idA+"', 'a')")
	content, err := os.ReadFile(good)
	require.NoError(t, err)
	other := func(name string, content []byte) string {
		file := filepath.Join(t.TempDir(), name)
		require.NoError(t, os.WriteFile(file, content, 0o600))
		return file
	}
	changed := append([]byte{}, content...)
	changed[len(changed)/2] ^= 1
	negative := source(t, "INSERT INTO items (id, code, number) VALUES ('"+idA+"', 'a', -5)")
	text := source(t, "INSERT INTO items (id, code, number) VALUES ('"+idA+"', 'a', 'many')")
	long := source(t, "INSERT INTO items (id, code) VALUES ('"+idA+"', '"+strings.Repeat("a", 300)+"')")

	for name, tt := range map[string]struct{ kind, file, passphrase, want string }{
		"wrong passphrase":    {"postgres18", good, "another passphrase", "passphrase is wrong"},
		"changed":             {"postgres18", other("changed", changed), passphrase, ""},
		"shortened":           {"sqlite", other("shortened", content[:len(content)-100]), passphrase, ""},
		"another file":        {"mysql8", other("text", []byte("hello")), passphrase, "not"},
		"missing":             {"sqlite", filepath.Join(t.TempDir(), "missing"), passphrase, ""},
		"negative number":     {"mysql8", negative, passphrase, "the column number of the table items has a number that is too large"},
		"text in a number":    {"mysql8", text, passphrase, "the column number of the table items has a value that does not fit to its type uint64"},
		"text that is long":   {"mariadb11", long, passphrase, "300 characters, but the column can only have 255"},
		"long only for mysql": {"postgres18", long, passphrase, "-"},
	} {
		t.Run(name, func(t *testing.T) {
			parallel(t)
			target := configFor(appDir(t, nil), newDatabase(t, tt.kind), "files")
			_, err := fastschema.RestoreBackup(t.Context(), target, tt.file, tt.passphrase)
			if tt.want == "-" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.want)
			assert.NotContains(t, err.Error(), "the database is incomplete")
			if tt.kind == "sqlite" {
				assert.NoFileExists(t, target.DBConfig.Name)
			} else {
				assert.Zero(t, tables(t, *target.DBConfig))
			}
			files, err := os.ReadDir(schemasOf(target.Dir))
			require.NoError(t, err)
			assert.Empty(t, files)
		})
	}
}

func TestRestoreNeedsAnEmptyDatabase(t *testing.T) {
	t.Parallel()
	file := source(t)
	eachKind2(t, func(t *testing.T, kind string) {
		config := configFor(appDir(t, nil), newDatabase(t, kind), "files")
		require.NoError(t, start(t, config).Shutdown())
		before := tables(t, *config.DBConfig)
		_, err := fastschema.RestoreBackup(t.Context(), config, file, passphrase)
		require.ErrorContains(t, err, "the database is not empty, it has the tables")
		assert.Equal(t, before, tables(t, *config.DBConfig))
	})

	config := configFor(appDir(t, map[string]string{"other": strings.ReplaceAll(itemJSON, "item", "other")}), newDatabase(t, "sqlite"), "files")
	_, err := fastschema.RestoreBackup(t.Context(), config, file, passphrase)
	require.ErrorContains(t, err, "other schema files than the backup: other")
}

func eachKind2(t *testing.T, test func(t *testing.T, kind string)) {
	t.Helper()
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			parallel(t)
			test(t, kind)
		})
	}
}

// refusesToStart checks that nobody takes a part of the data for all of it.
func refusesToStart(t *testing.T, config *fs.Config, file string) {
	t.Helper()
	const want = "has only a part of a backup"
	for _, store := range []string{"files", "database"} {
		for _, mode := range []string{"", "manual"} {
			again := configFor(config.Dir, *config.DBConfig, store)
			again.DBConfig.MigrationMode = mode
			_, err := fastschema.New(again)
			require.ErrorContains(t, err, want, "%s %s", store, mode)
		}
	}
	_, err := fastschema.ReadSchemaStatus(t.Context(), config)
	require.ErrorContains(t, err, want)
	_, err = fastschema.RestoreBackup(t.Context(), config, file, passphrase)
	require.ErrorContains(t, err, want)
}

// The databases find some problems only when the rows are written.
func TestRestoreFails(t *testing.T) {
	t.Parallel()
	same := source(t, "INSERT INTO items (id, code) VALUES ('"+idA+"', 'a')", "INSERT INTO items (id, code) VALUES ('"+idB+"', 'A')")
	missing := source(t, "INSERT INTO items (id, code, parent_id) VALUES ('"+idA+"', 'a', '"+idB+"')")
	const incomplete = "the restore has failed and the database is incomplete"
	eachKind2(t, func(t *testing.T, kind string) {
		config := configFor(appDir(t, nil), newDatabase(t, kind), "files")
		_, err := fastschema.RestoreBackup(t.Context(), config, missing, passphrase)
		require.ErrorContains(t, err, incomplete)
		assert.NotContains(t, err.Error(), "elete", "somebody else can have written to it")
		refusesToStart(t, config, missing)

		config = configFor(appDir(t, nil), newDatabase(t, kind), "files")
		_, err = fastschema.RestoreBackup(t.Context(), config, same, passphrase)
		if !strings.HasPrefix(kind, "m") {
			require.NoError(t, err, "both texts are different for this database")
			return
		}
		require.ErrorContains(t, err, incomplete+", so the app does not start with it")
		require.ErrorContains(t, err, "table items, rows 1 to 2: ", "and not the next table, whose rows are read already")
		refusesToStart(t, config, same)
	})
}

func TestRestoreIsInterrupted(t *testing.T) {
	t.Parallel()
	file := source(t, "INSERT INTO items (id, code) SELECT printf('0191d0f0-0000-7000-8000-%012d', value), value FROM "+
		"(WITH RECURSIVE c(value) AS (SELECT 1 UNION ALL SELECT value + 1 FROM c WHERE value < 30000) SELECT value FROM c)")
	eachKind2(t, func(t *testing.T, kind string) {
		config := configFor(appDir(t, nil), newDatabase(t, kind), "database")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		client := connect(t, func() db.Config { // SQLite creates the file, which stays empty.
			return *config.DBConfig
		}())
		go func() {
			for ctx.Err() == nil {
				var n int
				if client.DB().QueryRow("SELECT COUNT(*) FROM items").Scan(&n) == nil && n > 0 {
					cancel()
				}
			}
		}()
		_, err := fastschema.RestoreBackup(ctx, config, file, passphrase)
		require.ErrorIs(t, err, context.Canceled)
		require.ErrorContains(t, err, "the database is incomplete")
		refusesToStart(t, config, file)
	})
}

// What belongs to no schema is not in the backup, but it is named.
func TestNotIncluded(t *testing.T) {
	eachKind(t, func(t *testing.T, kind string) {
		config := configFor(appDir(t, map[string]string{"item": itemJSON}), newDatabase(t, kind), "database")
		app := start(t, config)
		for _, statement := range []string{"CREATE TABLE things_old_1 (a int)", "ALTER TABLE items ADD code_old_1 varchar(10)"} {
			_, err := app.DB().DB().Exec(statement)
			require.NoError(t, err)
		}
		file := filepath.Join(t.TempDir(), "a")
		summary, err := fastschema.CreateBackup(t.Context(), config, file, passphrase)
		require.NoError(t, err)
		assert.Equal(t, []string{"things_old_1"}, summary.Info.NotIncluded.Tables)
		assert.Equal(t, []string{"items.code_old_1"}, summary.Info.NotIncluded.Columns)
		assert.Len(t, summary.Info.NotIncluded.LeftOut, 3)

		_, err = app.DB().DB().Exec("ALTER TABLE items DROP COLUMN number")
		require.NoError(t, err)
		_, err = fastschema.CreateBackup(t.Context(), config, file+"b", passphrase)
		require.ErrorContains(t, err, "the column number of the table items does not exist. Apply the pending migrations first")
		assert.NoFileExists(t, file+"b")
	})
}

// With manual migrations, the commands have nothing to do after a restore.
func TestRestoreWithManualMigrations(t *testing.T) {
	t.Parallel()
	file := source(t, "INSERT INTO items (id, code) VALUES ('"+idA+"', 'a')")
	eachKind2(t, func(t *testing.T, kind string) {
		for _, store := range []string{"files", "database"} {
			config := configFor(appDir(t, nil), newDatabase(t, kind), store)
			config.DBConfig.MigrationMode = "manual"
			_, err := fastschema.RestoreBackup(t.Context(), config, file, passphrase)
			require.NoError(t, err)
			app := start(t, configFor(config.Dir, *config.DBConfig, store))
			assert.Len(t, records(t, app.DB(), "item"), 1)
			files, err := filepath.Glob(filepath.Join(config.Dir, "data", "migrations", "*.sql"))
			require.NoError(t, err)
			assert.Empty(t, files)
		}
	})
}

// A number that only MySQL can have.
func TestLargestNumber(t *testing.T) {
	t.Parallel()
	config := configFor(appDir(t, map[string]string{"item": itemJSON}), newDatabase(t, "mysql8"), "files")
	app := start(t, config)
	_, err := app.DB().DB().Exec("INSERT INTO items (id, code, number) VALUES ('" + idA + "', 'a', 18446744073709551615)")
	require.NoError(t, err)
	file := create(t, config)
	eachKind2(t, func(t *testing.T, kind string) {
		target := configFor(appDir(t, nil), newDatabase(t, kind), "files")
		_, err := fastschema.RestoreBackup(t.Context(), target, file, passphrase)
		if strings.HasPrefix(kind, "m") {
			require.NoError(t, err)
			assert.Equal(t, []string{"18446744073709551615"}, column(t, start(t, target).DB(), "SELECT number FROM items"))
			return
		}
		require.ErrorContains(t, err, "the column number of the table items has a number that is too large for the type uint64 (rows: 1)")
	})
}

// An ID of 0 stays 0. MySQL would count by itself.
func TestRestoreIDZero(t *testing.T) {
	t.Parallel()
	config := configFor(appDir(t, map[string]string{"slug": appSchemas["slug"], "node": appSchemas["node"]}), newDatabase(t, "sqlite"), "files")
	app := start(t, config)
	_, err := app.DB().DB().Exec("INSERT INTO nodes (id, name) VALUES (0, 'zero'), (7, 'seven')")
	require.NoError(t, err)
	file := create(t, config)
	eachKind2(t, func(t *testing.T, kind string) {
		target := configFor(appDir(t, nil), newDatabase(t, kind), "files")
		_, err := fastschema.RestoreBackup(t.Context(), target, file, passphrase)
		require.NoError(t, err)
		assert.Equal(t, []string{"0 zero", "7 seven"}, column(t, start(t, target).DB(), "SELECT id, name FROM nodes ORDER BY id"))
	})
}

// PostgreSQL would cut such a name, and MySQL refuses it.
func TestRestoreLongNames(t *testing.T) {
	t.Parallel()
	long := "a" + strings.Repeat("_long_name", 7)
	content := `{"name": "item", "namespace": "items", "label_field": "code", "fields": [
		{"type": "string", "name": "code", "label": "Code"}, {"type": "string", "name": "` + long + `", "label": "Long"}]}`
	config := configFor(appDir(t, map[string]string{"item": content}), newDatabase(t, "sqlite"), "files")
	app := start(t, config)
	_, err := app.DB().DB().Exec("INSERT INTO items (id, code, " + long + ") VALUES ('" + idA + "', 'a', 'kept')")
	require.NoError(t, err)
	file := create(t, config)
	eachKind2(t, func(t *testing.T, kind string) {
		target := configFor(appDir(t, nil), newDatabase(t, kind), "files")
		_, err := fastschema.RestoreBackup(t.Context(), target, file, passphrase)
		if kind == "sqlite" {
			require.NoError(t, err)
			assert.Equal(t, []string{"kept"}, column(t, start(t, target).DB(), "SELECT "+long+" FROM items"))
			return
		}
		require.ErrorContains(t, err, long)
		assert.Zero(t, tables(t, *target.DBConfig))
	})
}
