package schemastore

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFailedChange(t *testing.T) {
	onAllDatabases(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, "database")
		a.add("note", "title", "first", "body", "text")
		block := d.breakMigrations(t)
		err := a.update("note", variants()[1], "title", "headline")
		require.Error(t, err)
		assert.Equal(t, []string{"1 import applied", "2 api failed"}, a.versions())
		assert.NotEmpty(t, d.status(t, dir, "database").Last.Error)
		assert.Equal(t, []string{"first"}, a.values("note", "title"))
		assert.JSONEq(t, noteJSON, string(read(t, dir, "note")))
		assert.Equal(t, []string{"text"}, a.values("note", "body"))

		// The next change works, also after a restart.
		block()
		require.NoError(t, a.create(tagJSON))
		assert.Equal(t, "3 api applied", a.versions()[2])
		a.stop()
		a = d.start(t, dir, "database")
		assert.Equal(t, []string{"first"}, a.values("note", "title"))
		assert.True(t, d.status(t, dir, "database").IsOK())
	})
}

// breakMigrations makes a view that the namespace "memos" collides with. The migration does
// not see it, so only the statement fails.
func (d *target) breakMigrations(t *testing.T) (repair func()) {
	t.Helper()
	d.exec(t, "CREATE VIEW memos AS SELECT 1 AS x")
	return func() { d.exec(t, "DROP VIEW memos") }
}

// An interrupted change that cannot be completed must not keep the app from starting.
func TestInterruptedChangeThatFails(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, "database")
		a.add("note", "title", "first")
		require.NoError(t, a.create(tagJSON))
		// The process stopped before the first statement of this change.
		block := d.breakMigrations(t)
		require.Error(t, a.update("note", variants()[1], "title", "headline"))
		a.set(3, "state", "pending")
		a.set(3, "error", "")
		a.stop()
		d.expireLease(t)

		a = d.start(t, dir, "database")
		assert.Equal(t, "3 api failed", a.versions()[2])
		assert.Contains(t, a.logs(), "cannot be completed")
		assert.Equal(t, []string{"first"}, a.values("note", "title"))
		block()
		require.NoError(t, a.update("note", variants()[1], "title", "headline"))
		assert.Equal(t, []string{"first"}, a.values("note", "headline"))
		a.stop()

		// The content of an interrupted change is bad, after its renames.
		require.NoError(t, d.start(t, dir, "database").update("note", noteJSON, "headline", "title"))
		d.exec(t, "UPDATE _schema_versions SET state = 'pending', lease_until = 1, checksum = 'x' WHERE version = 5")
		a = d.start(t, dir, "database")
		assert.Equal(t, "5 api failed", a.versions()[4])
		assert.Equal(t, []string{"first"}, a.values("note", "headline"), "the renames are undone")
	})
}

// The error must not name a version that does not exist.
func TestBadFirstVersion(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		d.start(t, dir, "database").stop()
		d.set(t, "checksum", "x")
		_, err := d.open(t, dir, "database")
		require.ErrorContains(t, err, "schema import --dir")
		assert.NotContains(t, err.Error(), "schema export")
	})
}

func TestBadCurrentVersion(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, "database")
		a.add("note", "title", "first")
		require.NoError(t, a.create(tagJSON))
		a.stop()
		files := appDir(t, map[string]string{"note": noteJSON, "tag": tagJSON})

		for name, change := range map[string][2]string{
			"checksum": {"checksum", "x"}, "JSON": {"schemas", "{"}, "other object": {"schemas", "[]"},
		} {
			d.set(t, change[0], change[1])
			for range 2 {
				_, err := d.open(t, appDir(t, nil), "database")
				require.Error(t, err, name)
				assert.Contains(t, err.Error(), "schema import --dir")
				assert.Contains(t, err.Error(), "schema export --version")
			}
			status := d.status(t, dir, "database")
			assert.NotEmpty(t, status.Problem)
			assert.False(t, status.IsOK())

			// Files as the store do not need the copy.
			fromFiles := appDir(t, map[string]string{"note": noteJSON, "tag": tagJSON})
			if name == "JSON" {
				d.start(t, fromFiles, "files").stop()
				d.set(t, "checksum", "x")
			}

			result, err := fastschema.ImportSchemas(d.configFor(dir, "database"), schemasOf(files), false)
			require.NoError(t, err, name)
			assert.Positive(t, result.Version)
			a := d.start(t, dir, "database")
			assert.Equal(t, []string{"first"}, a.values("note", "title"))
			a.stop()
		}
	})
}

// The tables are changed, but the database does not store the result.
func TestResultIsStoredLater(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		if d.name == "sqlite" {
			t.Skip("its only writer would wait for the migration")
		}
		a := d.start(t, appDir(t, map[string]string{"note": noteJSON}), "database")
		a.add("note", "title", "first")
		client := d.connect(t)
		defer client.Close()

		// The lock of the row starts as soon as the renames are done.
		locked := make(chan *lock, 1)
		go func() { locked <- lockPending(client, "%renamed%") }()
		done := make(chan error, 1)
		go func() { done <- a.update("note", variants()[1], "title", "headline") }()
		held := <-locked
		require.NotNil(t, held)
		d.release()
		require.NoError(t, <-done, "the tables are changed, so the change is a success")
		assert.Equal(t, []string{"first"}, a.values("note", "headline"))
		assert.Equal(t, http.StatusServiceUnavailable, statusOf(a.create(tagJSON)))
		held.release()
		assert.Eventually(t, func() bool { return a.versions()[1] == "2 api applied" }, 25*time.Second, 200*time.Millisecond)
		assert.NoError(t, a.create(tagJSON))
	})
}

// The renames cannot be stored before they are done, after they are done, or before they are
// undone. An exchange of names looks the same before and after, so only the version shows it.
func TestRenamesThatCannotBeStored(t *testing.T) {
	t.Parallel()
	const later = "storing the renames"
	optional := strings.Replace(noteJSON, `"label": "Title"`, `"label": "Title", "optional": true`, 1)
	for name, tt := range map[string]struct {
		at     string // the first statement while the row is locked
		after  string
		fields []string
		err    string
	}{
		"before":          {at: "managed_objects", after: variants()[1], fields: []string{"title", "headline"}, err: later},
		"done":            {at: "RENAME", after: variants()[1], fields: []string{"title", "headline"}, err: later},
		"exchange":        {at: "RENAME", after: optional, fields: []string{"title", "body", "body", "title"}, err: later},
		"failed exchange": {at: "CREATE TABLE", after: withField(optional, marksField), fields: []string{"title", "body", "body", "title"}, err: "links"},
	} {
		t.Run(name, func(t *testing.T) {
			onEachKind(t, func(t *testing.T, d *target) {
				if d.name == "sqlite" {
					t.Skip("its only writer would wait for the migration")
				}
				log := &watcher{MockLogger: logger.CreateMockLogger(true), at: tt.at}
				a := d.start(t, appDir(t, map[string]string{"note": optional, "tag": tagJSON}), "database", func(config *fs.Config) {
					config.Logger, config.DBConfig.LogQueries, config.DBConfig.Logger = log, true, log
				})
				a.log = log.MockLogger
				a.add("note", "title", "first")
				d.exec(t, "CREATE VIEW links AS SELECT 1 AS x")
				client := d.connect(t)
				defer client.Close()
				held := (*lock)(nil)
				log.act = sync.OnceFunc(func() {
					if held = lockPending(client, "%"); held != nil {
						// The app gives up the first time after 15 seconds, and the second time after 30.
						time.AfterFunc(22*time.Second, held.release)
					}
				})
				d.release()
				log.armed.Store(true)
				err := a.update("note", tt.after, tt.fields...)
				require.NotNil(t, held)
				require.ErrorContains(t, err, tt.err)
				assert.Equal(t, []string{"first"}, a.values("note", "title"), a.logs())
				assert.NoError(t, a.create(strings.ReplaceAll(tagJSON, "tag", "other")))
				assert.Equal(t, []string{"1 import applied", "2 api failed", "3 api applied"}, a.versions())
			})
		})
	}
}

// watcher calls a function before the app executes a statement.
type watcher struct {
	*logger.MockLogger

	armed atomic.Bool
	at    string
	act   func()
}

func (w *watcher) WithContext(logger.LogContext, ...int) logger.Logger { return w }

func (w *watcher) Info(args ...any)  { w.look(args) }
func (w *watcher) Debug(args ...any) { w.look(args) }

func (w *watcher) look(args []any) {
	if w.armed.Load() && strings.Contains(fmt.Sprint(args...), w.at) {
		w.act()
	}
}

type lock struct{ release func() }

// lockPending waits for the pending version with these changes and locks its row.
func lockPending(client db.Client, changes string) *lock {
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(time.Millisecond) {
		tx, err := client.DB().BeginTx(context.Background(), nil)
		if err != nil {
			return nil
		}
		version := 0
		if tx.QueryRow("SELECT version FROM _schema_versions WHERE state = 'pending' AND changes LIKE '"+changes+"' FOR UPDATE").Scan(&version) == nil {
			return &lock{release: func() { _ = tx.Rollback() }}
		}
		_ = tx.Rollback()
	}
	return nil
}

func statusOf(err error) int {
	var e *errors.Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// Several servers with one database are not supported, but no schema must be lost.
func TestTwoServers(t *testing.T) {
	onAllDatabases(t, func(t *testing.T, d *target) {
		dirs := [2]string{appDir(t, map[string]string{"note": noteJSON}), appDir(t, nil)}
		apps := [2]*app{d.start(t, dirs[0], "database"), nil}
		apps[1] = d.start(t, dirs[1], "database")
		assert.Equal(t, []string{"1 import applied"}, apps[1].versions())

		require.NoError(t, apps[0].create(tagJSON))
		err := apps[1].create(strings.ReplaceAll(tagJSON, "tag", "other"))
		assert.Equal(t, http.StatusConflict, statusOf(err), "%v", err)
		assert.Equal(t, http.StatusConflict, statusOf(apps[1].update("note", variants()[1], "title", "headline")))
		assert.Len(t, apps[1].versions(), 2)
		apps[1].stop()

		// At the same time, one of them wins.
		apps[1] = d.start(t, dirs[1], "database")
		results := [2]error{}
		wait := sync.WaitGroup{}
		for i, name := range []string{"left", "right"} {
			wait.Go(func() { results[i] = apps[i].create(strings.ReplaceAll(tagJSON, "tag", name)) })
		}
		wait.Wait()
		winner := 0
		if results[0] != nil {
			winner = 1
		}
		require.NoError(t, results[winner])
		assert.Equal(t, http.StatusConflict, statusOf(results[1-winner]), "%v", results[1-winner])
		assert.Len(t, apps[0].versions(), 3)
		apps[0].stop()
		apps[1].stop()

		a := d.start(t, dirs[1-winner], "database")
		_, err = a.SchemaBuilder().Schema([]string{"left", "right"}[winner])
		assert.NoError(t, err)
	})
}

// The key alone does not help if the other change ends before this one is stored.
func TestDraftOfAnOldVersion(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		first, second := d.start(t, dir, "database"), d.start(t, dir, "database")
		draft, err := first.SchemaStore().NewDraft(t.Context(), schemastore.DraftOptions{})
		require.NoError(t, err)
		require.NoError(t, second.create(tagJSON))
		assert.Equal(t, http.StatusConflict, statusOf(draft.Commit(t.Context(), nil)))
		assert.Len(t, first.versions(), 2)
	})
}

// A second server waits for the first one that changes the schemas.
func TestStartDuringAChange(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, "database")
		require.NoError(t, a.create(tagJSON))
		a.stop()
		client := d.connect(t)
		defer client.Close()
		_, err := client.DB().Exec("UPDATE _schema_versions SET state = 'pending', owner = 'other', lease_until = 99999999999999 WHERE version = 2")
		require.NoError(t, err)

		_, err = fastschema.ImportSchemas(d.configFor(dir, "database"), "", false)
		require.ErrorContains(t, err, "not finished")
		time.AfterFunc(2*time.Second, func() {
			_, _ = client.DB().Exec("UPDATE _schema_versions SET state = 'applied' WHERE version = 2")
		})
		begin := time.Now()
		a = d.start(t, dir, "database")
		assert.Greater(t, time.Since(begin), time.Second)
		assert.Contains(t, a.logs(), "waiting")
		_, err = a.SchemaBuilder().Schema("tag")
		assert.NoError(t, err)
	})
}

// Both would have the same file on Windows and macOS. An import of several schemas does not
// ask the store for each name.
func TestNamesThatDifferInCase(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{"note": noteJSON}), "database")
		draft, err := a.SchemaStore().NewDraft(t.Context(), schemastore.DraftOptions{})
		require.NoError(t, err)
		require.NoError(t, draft.Save(parse(t, strings.NewReplacer(`"note"`, `"Note"`, `"notes"`, `"others"`).Replace(noteJSON))))
		assert.Equal(t, http.StatusBadRequest, statusOf(draft.Commit(t.Context(), nil)))
		assert.Len(t, a.versions(), 1)
	})
}

// A migration can take longer than the lease, and a process that stops releases it.
func TestLeaseOfAChange(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, "database")
		draft, err := a.SchemaStore().NewDraft(t.Context(), schemastore.DraftOptions{})
		require.NoError(t, err)
		require.NoError(t, draft.Save(parse(t, tagJSON)))
		require.NoError(t, draft.Commit(t.Context(), nil))

		client := d.connect(t)
		defer client.Close()
		lease := func() (until int64) {
			require.NoError(t, client.DB().QueryRow("SELECT lease_until FROM _schema_versions WHERE version = 2").Scan(&until))
			return until
		}
		before := lease()
		d.release()
		assert.Eventually(t, func() bool { return lease() > before }, 12*time.Second, 100*time.Millisecond)
		a.stop()
		assert.Zero(t, lease())

		a = d.start(t, dir, "database")
		assert.NotContains(t, a.logs(), "waiting")
		assert.Equal(t, "2 api applied", a.versions()[1])
		a.add("tag", "name", "go")
	})
}

// The size is checked before the row is read.
func TestVersionThatIsTooLarge(t *testing.T) {
	onAllDatabases(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		d.start(t, dir, "database").stop()
		text := `{"note":` + strings.Repeat(" ", schemastore.MaxSize) + noteJSON + `}`
		d.set(t, "schemas", text)
		d.set(t, "checksum", fmt.Sprintf("%x", sha256.Sum256([]byte(text))))
		_, err := d.open(t, dir, "database")
		require.ErrorContains(t, err, "the limit is 5242880")
	})
}

// The copy is only a help, so it must not stop anything.
func TestCopyThatCannotBeWritten(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, "database")
		require.NoError(t, os.RemoveAll(schemasOf(dir)))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "data", "schemas"), nil, 0o600))
		require.NoError(t, a.create(tagJSON))
		assert.Contains(t, a.logs(), "cannot be written")
		assert.Equal(t, "2 api applied", a.versions()[1])
	})
}
