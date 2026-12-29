package entdbadapter_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const noteSchema = `{"name": "note", "namespace": "notes", "label_field": "name", "fields": [
	{"type": "string", "name": "name", "label": "Name"}
]}`

// newNoteClient returns a client of a file in the directory "db". The directory "out" is empty.
func newNoteClient(t *testing.T, change func(*db.Config)) (client db.Client, dir string) {
	t.Helper()
	dir = filepath.ToSlash(t.TempDir())
	for _, name := range []string{"schemas", "migrations", "db", "out"} {
		require.NoError(t, os.Mkdir(filepath.Join(dir, name), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "schemas", "note.json"), []byte(noteSchema), 0o600))
	config := &db.Config{
		Driver: "sqlite", Name: dir + "/db/main.db", MigrationDir: dir + "/migrations", UseSoftDeletes: true, SQLiteOnlyMainFile: true,
	}
	change(config)
	client, err := entdbadapter.NewClient(config, utils.Must(schema.NewBuilderFromDir(dir+"/schemas")))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, client.Close()) })
	return client, dir
}

// fileStatements open or write another file. OUT is a directory.
var fileStatements = []string{
	`ATTACH 'OUT/a.db' AS a`, `ATTACH DATABASE 'OUT/a.db' AS a`, `aTtAcH "OUT/a.db" aS "a"`, `ATTACH ('OUT/' || 'a.db') AS a`,
	`ATTACH/**/DATABASE/**/'OUT/a.db'/**/AS/**/a`, "-- a comment\nATTACH -- another\n'OUT/a.db' AS a", "/* a */ ; ATTACH 'OUT/a.db' AS a",
	"\ufeffATTACH 'OUT/a.db' AS a", "\t\r\n\fATTACH 'OUT/a.db' AS a", `ATTACH 'file:///OUT/a.db?mode=rwc' AS a`, `ATTACH 'file:///OUT/a.db?vfs=os' AS a`,
	`ATTACH 'file:/shared.db?vfs=memdb' AS a`, `ATTACH ':memory:' AS a`, `ATTACH '' AS a`, `ATTACH NULL AS a`,
	`ATTACH (SELECT 'OUT/a.db') AS a`, `ATTACH 'OUT/a.db' AS a KEY 'k'`, `ATTACH x'2f' AS a`,
	`SELECT 1; ATTACH 'OUT/a.db' AS a`, `CREATE TABLE IF NOT EXISTS other (x); ATTACH 'OUT/a.db' AS a; CREATE TABLE a.t (x)`,
	`VACUUM INTO 'OUT/a.db'`, `VACUUM main INTO 'OUT/a.db'`, `vacuum/**/into('OUT/' || 'a.db')`, `VACUUM INTO 'file:///OUT/a.db?mode=rwc'`,
	`VACUUM`, `VACUUM main`,
}

func assertOnlyMainFile(t *testing.T, client db.Client, dir string) {
	t.Helper()
	for _, statement := range fileStatements {
		query := strings.ReplaceAll(statement, "OUT", dir+"/out")
		_, execErr := client.Exec(t.Context(), query)
		_, queryErr := client.Query(t.Context(), query)
		switch {
		case client.IsTx() && strings.HasPrefix(strings.ToUpper(statement), "VACUUM"):
			assert.ErrorContains(t, execErr, "within a transaction", statement)
			assert.ErrorContains(t, queryErr, "within a transaction", statement)
			continue
		case strings.Contains(strings.TrimPrefix(statement, "/* a */ ;"), "; "):
			assert.ErrorContains(t, queryErr, "multiple statements", statement)
		default:
			assert.ErrorContains(t, queryErr, "not permitted", statement)
		}
		assert.ErrorContains(t, execErr, "not permitted", statement)
	}

	for _, query := range []string{"DETACH main", "DETACH DATABASE temp", "DETACH a"} {
		_, err := client.Exec(t.Context(), query)
		assert.Error(t, err, query)
	}
	// This only shows the steps of the statement.
	_, _ = client.Query(t.Context(), "EXPLAIN ATTACH '"+dir+"/out/a.db' AS a")
	assertNoOtherFiles(t, client, dir)
}

func assertNoOtherFiles(t *testing.T, client db.Client, dir string) {
	t.Helper()
	databases, err := client.Query(t.Context(), "SELECT * FROM pragma_database_list WHERE name <> 'temp'")
	require.NoError(t, err)
	assert.Len(t, databases, 1)
	assert.Empty(t, utils.Must(os.ReadDir(filepath.Join(dir, "out"))))
	for _, file := range utils.Must(os.ReadDir(filepath.Join(dir, "db"))) {
		assert.Contains(t, []string{"main.db", "main.db-wal", "main.db-shm", "main.db-journal"}, file.Name())
	}
}

func TestSQLiteOnlyMainFile(t *testing.T) {
	for _, journal := range []string{"wal", "delete"} {
		t.Run(journal, func(t *testing.T) {
			client, dir := newNoteClient(t, func(config *db.Config) { config.SQLiteJournalMode = journal })
			assertOnlyMainFile(t, client, dir)

			tx, err := client.Tx(t.Context())
			require.NoError(t, err)
			assertOnlyMainFile(t, tx, dir)
			require.NoError(t, tx.Rollback())
		})
	}
}

// Each connection of the pool has the limit, also those that are opened later.
func TestSQLiteOnlyMainFileOfAllConnections(t *testing.T) {
	client, dir := newNoteClient(t, func(config *db.Config) { config.MaxOpenConns = 5 })
	for range 2 {
		client.DB().SetMaxIdleConns(0) // closes the connections
		client.DB().SetMaxIdleConns(5)
		connections := []*sql.Conn{}
		for range 5 {
			connections = append(connections, utils.Must(client.DB().Conn(t.Context())))
		}
		assert.Equal(t, 5, client.DB().Stats().OpenConnections)
		for _, connection := range connections {
			for _, query := range []string{"ATTACH 'OUT/a.db' AS a", "VACUUM INTO 'OUT/a.db'", "VACUUM"} {
				_, err := connection.ExecContext(t.Context(), strings.ReplaceAll(query, "OUT", dir+"/out"))
				assert.ErrorContains(t, err, "max 0", query)
			}
			assert.NoError(t, connection.Close())
		}
	}
	assert.Empty(t, utils.Must(os.ReadDir(filepath.Join(dir, "out"))))
}

func TestSQLiteOnlyMainFileKeepsContent(t *testing.T) {
	client, dir := newNoteClient(t, func(*db.Config) {})
	model := utils.Must(client.Model("note"))
	id := utils.Must(model.CreateFromJSON(t.Context(), `{"name": "one"}`))
	utils.Must(model.CreateFromJSON(t.Context(), `{"name": "two"}`))
	assert.Equal(t, 1, utils.Must(model.Mutation().Where(db.EQ("id", id)).Update(t.Context(), entity.New().Set("name", "new"))))
	assert.Equal(t, 1, utils.Must(model.Mutation().Where(db.EQ("id", id)).Delete(t.Context())))
	assert.Equal(t, 1, utils.Must(model.Query().Count(t.Context(), nil)))
	assert.Len(t, utils.Must(client.Query(t.Context(), "SELECT * FROM notes")), 2, "a soft delete keeps the record")

	// SQLite can only change a column with a copy of the table.
	for name, fields := range map[string]string{
		"unique": `{"type": "string", "name": "name", "label": "Name", "unique": true}, {"type": "int64", "name": "size", "label": "Size", "optional": true}`,
		"text":   `{"type": "text", "name": "name", "label": "Name", "optional": true}`,
	} {
		changed := strings.Replace(noteSchema, `{"type": "string", "name": "name", "label": "Name"}`, fields, 1)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "schemas", "note.json"), []byte(changed), 0o600))
		builder := utils.Must(schema.NewBuilderFromDir(dir + "/schemas"))
		reloaded, err := client.Reload(t.Context(), builder, &db.Changes{}, false)
		require.NoError(t, err)
		client = reloaded // closing the first one does nothing now
		t.Cleanup(func() { assert.NoError(t, reloaded.Close()) })
		utils.Must(utils.Must(client.Model("note")).CreateFromJSON(t.Context(), `{"name": "`+name+`"}`))
		assertOnlyMainFile(t, client, dir)
	}
	assert.Equal(t, 3, utils.Must(utils.Must(client.Model("note")).Query().Count(t.Context(), nil)))
	require.NoError(t, client.GenerateMigrationFiles(t.Context(), "nothing"))
	utils.Must(client.Exec(t.Context(), "PRAGMA wal_checkpoint(TRUNCATE)"))
	utils.Must(client.Exec(t.Context(), "ANALYZE; REINDEX; CREATE TEMP TABLE x (a); DROP TABLE x"))
}

func TestSQLiteOtherFilesByDefault(t *testing.T) {
	client, dir := newNoteClient(t, func(config *db.Config) { config.SQLiteOnlyMainFile, config.MaxOpenConns = false, 1 })
	for _, query := range []string{"ATTACH 'OUT/a.db' AS a", "CREATE TABLE a.t (x)", "DETACH a", "VACUUM INTO 'OUT/b.db'", "VACUUM"} {
		_, err := client.Exec(t.Context(), strings.ReplaceAll(query, "OUT", dir+"/out"))
		assert.NoError(t, err, query)
	}
	assert.Len(t, utils.Must(os.ReadDir(filepath.Join(dir, "out"))), 2)
}
