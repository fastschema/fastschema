package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/backup"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// server is an instance of an app that makes backups.
type server struct {
	*fastschema.App

	t     *testing.T
	http  http.HandlerFunc
	token string
}

func startServer(t *testing.T, config *fs.Config, backupDir string, isNew bool) *server {
	t.Helper()
	config.BackupConfig = &fs.BackupConfig{Enabled: true, Dir: backupDir}
	app, err := fastschema.New(config)
	require.NoError(t, err)
	t.Cleanup(func() { _ = app.Shutdown() })
	if isNew {
		setup(t, app)
	}
	s := &server{App: app, t: t}
	s.http, err = app.HTTPAdaptor()
	require.NoError(t, err)
	_, login := s.send("POST", "/api/auth/local/login", `{"login": "admin", "password": "admin-password"}`)
	s.token, _ = login["token"].(string)
	require.NotEmpty(t, s.token)
	return s
}

func (s *server) send(method, path, body string) (int, map[string]any) {
	s.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp := httptest.NewRecorder()
	s.http(resp, req)
	answer := struct{ Data map[string]any }{}
	_ = json.Unmarshal(resp.Body.Bytes(), &answer)
	return resp.Code, answer.Data
}

func (s *server) begin() (int, string) {
	s.t.Helper()
	status, data := s.send("POST", "/api/backup", `{"passphrase": "`+passphrase+`"}`)
	id, _ := data["id"].(string)
	return status, id
}

func (s *server) wait(id string) map[string]any {
	s.t.Helper()
	for {
		status, data := s.send("GET", "/api/backup/"+id, "")
		require.Equal(s.t, 200, status)
		if data["state"] != "running" {
			return data
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func eachKind(t *testing.T, test func(t *testing.T, kind string)) {
	t.Helper()
	t.Parallel()
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			parallel(t)
			test(t, kind)
		})
	}
}

// numbers returns a query for the numbers from 1 to n, which is 10000 at most.
func numbers(client db.Client, n int) string {
	if client.Dialect() == dialect.Postgres {
		return fmt.Sprintf("(SELECT generate_series(1, %d) AS n) numbers", n)
	}
	digits := "(SELECT 0 d UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 " +
		"UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9)"
	return fmt.Sprintf("(SELECT 1 + a.d + 10*b.d + 100*c.d + 1000*d.d AS n FROM %s a, %s b, %s c, %s d) numbers WHERE n <= %d",
		digits, digits, digits, digits, n)
}

// The two tables get their rows together, so a backup has as many rows of one as of the
// other. Nobody waits long for the backup.
func TestWritesDuringBackup(t *testing.T) {
	eachKind(t, func(t *testing.T, kind string) {
		s := startServer(t, configFor(appDir(t, map[string]string{
			"left":  `{"name": "left", "namespace": "lefts", "label_field": "name", "fields": [{"type": "text", "name": "name", "label": "Name"}]}`,
			"right": `{"name": "right", "namespace": "rights", "label_field": "name", "fields": [{"type": "text", "name": "name", "label": "Name"}]}`,
		}), newDatabase(t, kind), "files"), t.TempDir(), true)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var written atomic.Int64
		var slowest atomic.Int64
		write := func(n int) error {
			begin := time.Now()
			tx, err := s.DB().DB().Begin()
			if err != nil {
				return err
			}
			for _, table := range []string{"lefts", "rights"} {
				for range n {
					if _, err := tx.Exec(fmt.Sprintf("INSERT INTO %s (id, name) VALUES ('%s', '%s')", table, uuid.NewString(), strings.Repeat(uuid.NewString(), 10))); err != nil {
						_ = tx.Rollback()
						return err
					}
				}
			}
			slowest.Store(max(slowest.Load(), time.Since(begin).Milliseconds()))
			written.Add(int64(n))
			return tx.Commit()
		}
		for range 10 {
			require.NoError(t, write(300))
		}
		slowest.Store(0)

		var writer sync.WaitGroup
		writer.Go(func() {
			for ctx.Err() == nil {
				assert.NoError(t, write(5))
			}
		})
		for range 3 {
			before := written.Load()
			status, id := s.begin()
			require.Equal(t, 200, status)
			done := s.wait(id)
			require.Equal(t, "success", done["state"], done["error"])
			during := written.Load() - before
			assert.Positive(t, during)
			file, err := os.Open(filepath.Join(s.Config().BackupConfig.Dir, done["file"].(string)))
			require.NoError(t, err)
			info, manifest, err := backup.Verify(file, passphrase)
			require.NoError(t, err)
			require.NoError(t, file.Close())
			rows := map[string]int64{}
			for i, table := range info.Tables {
				rows[table.Name] = manifest.Tables[i].Rows
			}
			assert.Equal(t, rows["lefts"], rows["rights"])
			assert.GreaterOrEqual(t, rows["lefts"], before)
			t.Logf("%s: %d rows, %d were written during the backup, the slowest write took %d ms", kind, rows["lefts"], during, slowest.Load())
		}
		cancel()
		writer.Wait()
		assert.Less(t, slowest.Load(), int64(5000))
	})
}

func TestTwoInstancesBeginTogether(t *testing.T) {
	eachKind(t, func(t *testing.T, kind string) {
		dir, backups, database := appDir(t, nil), t.TempDir(), newDatabase(t, kind)
		first := startServer(t, configFor(dir, database, "files"), backups, true)
		second := startServer(t, configFor(dir, database, "files"), backups, false)
		for range 5 {
			var group sync.WaitGroup
			var mu sync.Mutex
			started, refused := []string{}, 0
			for i := range 16 {
				group.Go(func() {
					status, id := []*server{first, second}[i%2].begin()
					mu.Lock()
					defer mu.Unlock()
					if status == 200 {
						started = append(started, id)
					} else {
						assert.Equal(t, 409, status)
						refused++
					}
				})
			}
			group.Wait()
			assert.NotEmpty(t, started)
			for _, id := range started {
				assert.Equal(t, "success", second.wait(id)["state"], "both instances see it")
			}
			// More than one is only possible after the end of another one.
			assert.Equal(t, 16, len(started)+refused)
		}
		assert.Zero(t, countRows(t, first.DB(), "_backups WHERE state = 'running'"))
	})
}

func countRows(t *testing.T, client db.Client, from string) (n int) {
	t.Helper()
	require.NoError(t, client.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+from).Scan(&n))
	return n
}

// runElsewhere adds a backup that another instance makes, whose lease ends after some time.
func runElsewhere(t *testing.T, client db.Client, lease time.Duration) {
	t.Helper()
	id, now := uuid.NewString(), entdbadapter.CurrentTimeSQL[client.Dialect()]
	size := map[string]string{dialect.MySQL: "`size`, records, tables"}[client.Dialect()]
	if size == "" {
		size = "size, records, tables"
	}
	_, err := client.DB().ExecContext(t.Context(), fmt.Sprintf("INSERT INTO _backups (id, file, state, slot, lease_until, error, created_by, "+
		"started_at, finished_at, %s, tables_total, not_included, problems) VALUES ('%s', 'x', 'running', 'running', %s + %d, '', 'admin', 1, 0, 0, 0, 0, 0, '', '')",
		size, id, now, lease.Milliseconds()))
	require.NoError(t, err)
}

// A change of a table would wait for the backup, and all statements for the change.
func TestSchemaChangesWaitForBackup(t *testing.T) {
	eachKind(t, func(t *testing.T, kind string) {
		dir, database := appDir(t, nil), newDatabase(t, kind)
		s := startServer(t, configFor(dir, database, "files"), t.TempDir(), true)
		page := func(name string) string {
			return strings.ReplaceAll(`{"name": "page", "namespace": "pages", "label_field": "name", "fields": [{"type": "string", "name": "name", "label": "Name"}]}`, "page", name)
		}

		runElsewhere(t, s.DB(), 4*time.Second)
		status, _ := s.send("POST", "/api/schema", page("one"))
		assert.Equal(t, 409, status)

		// The start of an instance with other files.
		require.NoError(t, os.WriteFile(filepath.Join(schemasOf(dir), "two.json"), []byte(page("two")), 0o600))
		begin := time.Now()
		second := startServer(t, configFor(dir, database, "files"), s.Config().BackupConfig.Dir, false)
		if kind != "sqlite" { // It has no queue for changes.
			assert.Greater(t, time.Since(begin), 2*time.Second)
		}
		assert.Less(t, time.Since(begin), 25*time.Second)

		// A lease that has ended does not count anymore, and the next backup cleans it up.
		require.Eventually(t, func() bool {
			status, id := second.begin()
			return status == 200 && second.wait(id)["state"] == "success"
		}, 20*time.Second, 200*time.Millisecond)
		assert.Zero(t, countRows(t, s.DB(), "_backups WHERE state = 'running'"))
		status, _ = s.begin()
		assert.Equal(t, 409, status, "the first instance does not know the new schema")
	})
}

func TestSchemaChangeGivesUp(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"mysql8", "postgres18"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel() // It only waits.
			dir, database := appDir(t, nil), newDatabase(t, kind)
			s := startServer(t, configFor(dir, database, "files"), t.TempDir(), true)
			runElsewhere(t, s.DB(), time.Hour)
			require.NoError(t, os.WriteFile(filepath.Join(schemasOf(dir), "two.json"), []byte(
				`{"name": "two", "namespace": "twos", "label_field": "name", "fields": [{"type": "string", "name": "name", "label": "Name"}]}`), 0o600))
			_, err := fastschema.New(configFor(dir, database, "files"))
			require.ErrorContains(t, err, "a backup of the database is running")
			start(t, configFor(appDir(t, nil), database, "files")) // Nothing has to be changed.
		})
	}
}

const bigJSON = `{"name": "big", "namespace": "bigs", "label_field": "name", "fields": [
	{"type": "uint64", "name": "id", "label": "ID", "filterable": true, "sortable": true, "db": {"attr": "UNSIGNED", "key": "PRI", "increment": true}},
	{"type": "text", "name": "name", "label": "Name"}
]}`

// The memory does not grow with the table: its content is many times larger than the limit.
func TestLargeTable(t *testing.T) {
	const rows, size, limit = 100_000, 4096, 40 << 20
	for _, kind := range kinds { // One after the other, because they share the memory.
		t.Run(kind, func(t *testing.T) {
			config := configFor(appDir(t, map[string]string{"big": bigJSON}), newDatabase(t, kind), "files")
			app := start(t, config)
			text := map[string]string{
				dialect.SQLite: "hex(randomblob(2048))", dialect.MySQL: "REPEAT(MD5(n), 128)", dialect.Postgres: "REPEAT(MD5(n::text), 128)",
			}[app.DB().Dialect()]
			for range rows / 10_000 {
				_, err := app.DB().DB().Exec("INSERT INTO bigs (name) SELECT " + text + " FROM " + numbers(app.DB(), 10_000))
				require.NoError(t, err)
			}

			// What is still in use after a garbage collection. HeapAlloc also has the garbage.
			used := func() uint64 {
				sample := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
				metrics.Read(sample)
				return sample[0].Value.Uint64()
			}
			measure := func(name string, run func()) {
				runtime.GC()
				before, highest := used(), uint64(0)
				ctx, cancel := context.WithCancel(t.Context())
				var sampler sync.WaitGroup
				sampler.Go(func() {
					for ctx.Err() == nil {
						highest = max(highest, used())
						time.Sleep(5 * time.Millisecond)
					}
				})
				begin := time.Now()
				run()
				cancel()
				sampler.Wait()
				highest -= min(highest, before)
				t.Logf("%s: %s of %d MiB in %.1f s with %d MiB of memory", kind, name, rows*size>>20, time.Since(begin).Seconds(), highest>>20)
				// The key alone needs 128 MiB for a moment.
				assert.Less(t, highest, uint64(128<<20+limit))
			}
			var file string
			measure("backup", func() { file = create(t, config) })
			target := configFor(appDir(t, nil), newDatabase(t, kind), "files")
			measure("restore", func() {
				result, err := fastschema.RestoreBackup(t.Context(), target, file, passphrase)
				require.NoError(t, err)
				assert.GreaterOrEqual(t, result.Manifest.Rows(), int64(rows))
			})
			restored := start(t, target)
			assert.Equal(t, rows, countRows(t, restored.DB(), "bigs"))
		})
	}
}
