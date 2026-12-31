package backup

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func manyItems(n int) string {
	return "INSERT INTO items (id, code) SELECT printf('0191d0f0-0000-7000-8000-%012d', value), printf('%09d', value) FROM " +
		fmt.Sprintf("(WITH RECURSIVE c(value) AS (SELECT 1 UNION ALL SELECT value + 1 FROM c WHERE value < %d) SELECT value FROM c)", n)
}

// waitForRestore returns when a restore has looked at the empty database and reads the file.
func waitForRestore(t *testing.T, config db.Config, kind string) {
	t.Helper()
	if kind == "sqlite" {
		require.Eventually(t, func() bool {
			_, err := os.Stat(config.Name)
			return err == nil
		}, 30*time.Second, 5*time.Millisecond)
		time.Sleep(200 * time.Millisecond)
		return
	}
	client := connect(t, config)
	defer client.Close()
	require.Eventually(t, func() bool {
		from := "information_schema.processlist WHERE db = '" + config.Name + "'"
		if kind == "postgres18" {
			from = "pg_stat_activity WHERE datname = '" + config.Name + "'"
		}
		return countRows(t, client, from) > 1
	}, 30*time.Second, 5*time.Millisecond)
	time.Sleep(200 * time.Millisecond)
}

// An app that is started while the restore still reads the file keeps its database.
func TestDatabaseIsUsedDuringTheCheck(t *testing.T) {
	t.Parallel()
	good := source(t, manyItems(200_000)) // about a second to read
	content, err := os.ReadFile(good)
	require.NoError(t, err)
	bad := filepath.Join(t.TempDir(), "bad")
	require.NoError(t, os.WriteFile(bad, content[:len(content)-1000], 0o600))
	onEach(t, dialects, func(t *testing.T, kind string) {
		for file, want := range map[string]string{good: "nothing was written, because something else has used the database", bad: "damaged"} {
			if file == bad && kind != "sqlite" {
				continue // Only a new SQLite file would be deleted.
			}
			database := newDatabase(t, kind)
			done := make(chan error, 1)
			go func() {
				_, err := fastschema.RestoreBackup(t.Context(), configFor(appDir(t, nil), database, "files"), file, passphrase)
				done <- err
			}()
			waitForRestore(t, database, kind)
			client := connect(t, database)
			_, err := client.DB().Exec("CREATE TABLE others (a int)")
			require.NoError(t, err)
			_, err = client.DB().Exec("INSERT INTO others VALUES (1)")
			require.NoError(t, err)
			require.NoError(t, client.Close(), "Windows does not delete an open file")
			select {
			case err := <-done:
				t.Fatal("the restore was too fast for this test", err)
			default:
			}

			err = <-done
			require.ErrorContains(t, err, want)
			assert.NotContains(t, err.Error(), "elete")
			if kind == "sqlite" {
				assert.FileExists(t, database.Name)
			}
			assert.Equal(t, 1, tables(t, database), "neither the marker nor another table")
			assert.Equal(t, 1, countRows(t, connect(t, database), "others"))
		}
	})
}

// One of two restores wins, and the other one does not call its database incomplete.
func TestTwoRestores(t *testing.T) {
	t.Parallel()
	file := source(t, manyItems(20_000))
	onEach(t, dialects, func(t *testing.T, kind string) {
		database := newDatabase(t, kind)
		dirs, done := []string{appDir(t, nil), appDir(t, nil)}, make(chan error, 2)
		for _, dir := range dirs {
			go func() {
				_, err := fastschema.RestoreBackup(t.Context(), configFor(dir, database, "database"), file, passphrase)
				done <- err
			}()
		}
		first, second := <-done, <-done
		if first == nil {
			first, second = second, first
		}
		require.NoError(t, second)
		require.Error(t, first)
		assert.NotContains(t, first.Error(), "the restore has failed")
		assert.NotContains(t, first.Error(), "elete")
		assert.Equal(t, 20_000, countRows(t, start(t, configFor(dirs[0], database, "database")).DB(), "items"))
	})
}

// The schemas of a backup belong to its rows.
func TestSchemasWereChanged(t *testing.T) {
	t.Parallel()
	onEach(t, []string{"sqlite", "mysql8"}, func(t *testing.T, kind string) {
		s := startServer(t, configFor(appDir(t, nil), newDatabase(t, kind), "database"), t.TempDir(), true)
		status, id := s.begin()
		require.Equal(t, 200, status)
		require.Equal(t, "success", s.wait(id)["state"])

		// Another instance has changed them, and this one does not know it yet.
		_, err := s.DB().DB().Exec("UPDATE _schema_versions SET version = version + 1")
		require.NoError(t, err)
		_, id = s.begin()
		failed := s.wait(id)
		assert.Equal(t, "failed", failed["state"])
		assert.Contains(t, failed["error"], "the schemas were changed to version 2, but this app still uses version 1")
	})
}

// The client of the app is replaced while a backup reads with the one before.
func TestReloadDuringBackup(t *testing.T) {
	t.Parallel()
	onEach(t, dialects, func(t *testing.T, kind string) {
		s := startServer(t, configFor(appDir(t, map[string]string{"big": bigJSON}), newDatabase(t, kind), "files"), t.TempDir(), true)
		text := map[string]string{"sqlite": "hex(randomblob(8192))", "postgres18": "REPEAT(MD5(n::text), 512)"}[kind]
		if text == "" {
			text = "REPEAT(MD5(n), 512)"
		}
		rows, reloads := 0, 0
		var done map[string]any
		// On a fast database, the backup needs more rows to still run after two reloads.
		for more := 1000; reloads < 2 && more <= 8000; more *= 2 {
			_, err := s.DB().DB().Exec("INSERT INTO bigs (name) SELECT " + text + " FROM " + numbers(s.DB(), more))
			require.NoError(t, err)
			rows += more
			status, id := s.begin()
			require.Equal(t, 200, status)
			for reloads = 0; ; reloads++ {
				_, data := s.send("GET", "/api/backup/"+id, "")
				if data["state"] != "running" {
					break
				}
				require.NoError(t, s.Reload(t.Context(), nil))
			}
			done = s.wait(id)
			require.Equal(t, "success", done["state"], done["error"])
		}
		assert.Greater(t, reloads, 1)
		t.Logf("%s: %d reloads with %d rows", kind, reloads, rows)

		target := configFor(appDir(t, nil), newDatabase(t, "sqlite"), "files")
		_, err := fastschema.RestoreBackup(t.Context(), target, filepath.Join(s.Config().BackupConfig.Dir, done["file"].(string)), passphrase)
		require.NoError(t, err)
		assert.Equal(t, rows, countRows(t, connect(t, *target.DBConfig), "bigs"))
	})
}
