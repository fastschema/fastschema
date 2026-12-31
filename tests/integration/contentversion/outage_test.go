package contentversion

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// watchedLog calls a function once, before a statement with a text is executed.
type watchedLog struct {
	*logger.MockLogger

	mu   sync.Mutex
	text string
	call func()
}

func (w *watchedLog) WithContext(logger.LogContext, ...int) logger.Logger { return w }
func (w *watchedLog) Info(args ...any)                                    { w.find(args) }
func (w *watchedLog) Debug(args ...any)                                   { w.find(args) }
func (w *watchedLog) find(args []any) {
	w.mu.Lock()
	call := w.call
	if call == nil || !strings.Contains(fmt.Sprint(args...), w.text) {
		w.mu.Unlock()
		return
	}
	w.call = nil
	w.mu.Unlock()
	call()
}

// endConnections ends all connections to a database of MySQL or MariaDB.
func (d *target) endConnections() {
	config := d.config
	admin := u.Must(entdbadapter.Connect(&config, u.Must(schema.NewBuilderFromSchemas("", nil))))
	defer func() { _ = admin.Close() }()
	rows := u.Must(admin.DB().Query("SELECT id FROM information_schema.processlist WHERE db = DATABASE() AND id <> CONNECTION_ID()"))
	ids := []int64{}
	for rows.Next() {
		id := int64(0)
		_ = rows.Scan(&id)
		ids = append(ids, id)
	}
	_ = rows.Close()
	for _, id := range ids {
		_, _ = admin.DB().Exec(fmt.Sprintf("KILL %d", id)) // It can have ended.
	}
}

// MySQL commits a renamed table at once. If the connection is lost before the versions get the new
// name too, they stay until somebody corrects the names as the log says.
func TestHistoryAfterALostConnection(t *testing.T) {
	onDatabases(t, func(t *testing.T, d *target) {
		if d.config.Driver != "mysql" {
			t.Skip("the rename and the versions are in one transaction")
		}
		log := &watchedLog{MockLogger: logger.CreateMockLogger(true), text: "SET `table_name` = 'spots'"}
		dir := appDir(t, map[string]string{"item": titledSchema("item", "items")})
		a := d.start(t, dir, func(c *fs.Config) { c.Logger, c.DBConfig.Logger, c.DBConfig.LogQueries = log, log, true })
		id := a.create("item", map[string]any{"title": "a"})
		a.ok("PUT", "/api/content/item/"+id, map[string]any{"title": "b"})
		log.mu.Lock()
		log.call = d.endConnections
		log.mu.Unlock()
		status, _ := a.change("item", nil, nil, func(data map[string]any) { data["namespace"] = "spots" })
		require.Equal(t, 500, status)
		a.log = log.MockLogger
		assert.True(t, a.logs("not known whether its renames were undone: table spots (before: items)",
			"the column table_name of _content_versions must have the old name too"))
		_ = a.Shutdown()

		a = d.start(t, dir)
		require.NoError(t, a.Services().Version().Cleanup(t.Context(), time.Now()))
		assert.Equal(t, "1 create, 2 update", a.versions("items", id))
		a.exec("DROP TABLE items")
		a.exec("RENAME TABLE spots TO items")
		require.NoError(t, a.Shutdown())
		a = d.start(t, dir)
		assert.Equal(t, "b", a.ok("GET", "/api/content/item/"+id, nil)["title"])
		assert.Equal(t, "a", a.versionData("/api/content/item/"+id, 1)["title"])
	})
}
