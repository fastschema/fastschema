package schemastore

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The app goes on after an error, so its schemas and its tables must match at once. The
// server ends all connections of the app before each statement of a change.
func TestConnectionLostDuringAChange(t *testing.T) { testLostConnection(t, "database") }

func TestConnectionLostDuringAChangeOfFiles(t *testing.T) { testLostConnection(t, "files") }

func testLostConnection(t *testing.T, store string) {
	onAllDatabases(t, func(t *testing.T, d *target) {
		if d.name == "sqlite" {
			t.Skip("it has no server")
		}
		log := &killer{MockLogger: logger.CreateMockLogger(true)}
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, store, func(config *fs.Config) {
			config.Logger, config.DBConfig.LogQueries, config.DBConfig.Logger = log, true, log
		})
		a.log = log.MockLogger
		a.add("note", "title", "first")
		admin := d.connect(t)
		defer admin.Close()
		log.act = func() { endOtherConnections(t, admin) }

		fields := [2]string{"title", "headline"}
		now, failed := 0, 0
		for log.at = 1; ; log.at++ {
			next := 1 - now
			log.step.Store(0)
			log.armed.Store(true)
			err := a.update("note", variants()[next], fields[now], fields[next])
			log.armed.Store(false)
			reached := log.step.Load() >= log.at
			if err == nil {
				now = next
			} else {
				failed++
			}

			note, e := a.SchemaBuilder().Schema("note")
			require.NoError(t, e)
			require.True(t, note.HasField(fields[now]), "step %d: %v", log.at, err)
			require.Equal(t, []string{"first"}, a.values("note", fields[now]), "step %d: %v", log.at, err)
			assert.JSONEq(t, variants()[now], string(read(t, dir, "note")), "step %d", log.at)
			require.Eventually(t, func() bool {
				versions := strings.Join(a.versions(), " ")
				return !strings.Contains(versions, "pending")
			}, 20*time.Second, 100*time.Millisecond)
			assert.True(t, d.status(t, dir, store).IsOK(), "step %d", log.at)
			if !reached {
				break
			}
		}
		t.Logf("%d steps, %d failed", log.at-1, failed)
		assert.Positive(t, failed)
		assert.NotEqual(t, http.StatusConflict, statusOf(a.create(tagJSON)))
	})
}

func endOtherConnections(t *testing.T, admin db.Client) {
	if admin.Dialect() == "postgres" {
		_, err := admin.DB().Exec("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid()")
		assert.NoError(t, err)
		return
	}
	rows, err := admin.DB().Query("SELECT id FROM information_schema.processlist WHERE db = DATABASE() AND id <> CONNECTION_ID()")
	if !assert.NoError(t, err) {
		return
	}
	defer rows.Close()
	statements := []string{}
	for rows.Next() {
		id := ""
		assert.NoError(t, rows.Scan(&id))
		statements = append(statements, "KILL "+id)
	}
	assert.NoError(t, rows.Err())
	for _, statement := range statements {
		_, _ = admin.DB().Exec(statement) // It can have ended.
	}
}
