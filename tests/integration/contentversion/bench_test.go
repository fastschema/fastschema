package contentversion

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/require"
)

// TestMeasure prints what versions cost. It only runs with MEASURE_VERSIONS=1.
func TestMeasure(t *testing.T) {
	if os.Getenv("MEASURE_VERSIONS") == "" {
		t.Skip("set MEASURE_VERSIONS=1 to measure")
	}

	const records, updates = 1000, 200
	off := strings.Replace(noteSchema, `"versions": {"keep": 5}, `, "", 1)
	on := strings.Replace(noteSchema, `{"keep": 5}`, `{"keep": 30}`, 1)
	// Only one database is measured at a time. What is not measured may run next to others.
	var turn sync.RWMutex
	onDatabases(t, func(t *testing.T, d *target) {
		for name, content := range map[string]string{"off": off, "on": on} {
			config := d.config
			if d.config.Driver == "sqlite" {
				config.Name = t.TempDir() + "/measure.db"
			} else {
				server := d.config
				server.Name = map[string]string{"mysql": "mysql", "pgx": "postgres"}[server.Driver]
				config = newDatabase(t, server, "")
			}
			a := (&target{d.name, config}).start(t, appDir(t, map[string]string{"note": content, "tag": tagSchema}))
			model := u.Must(a.DB().Model("note"))
			body := strings.Repeat("A sentence of the text. ", 80) // about 2 KB
			ids := []any{}
			for i := range records {
				turn.RLock()
				id, err := model.Create(t.Context(), entity.New().Set("title", fmt.Sprint(i)).Set("body", body).Set("views", 0))
				turn.RUnlock()
				require.NoError(t, err)
				ids = append(ids, id)
			}

			const rounds = 5
			single, bulk := make([]time.Duration, 0, updates), make([]time.Duration, 0, rounds)
			func() {
				turn.Lock()
				defer turn.Unlock()
				for i := range updates {
					start := time.Now()
					_, err := model.Mutation().Where(db.EQ("id", ids[i])).Update(t.Context(), entity.New().Set("views", i+1))
					require.NoError(t, err)
					single = append(single, time.Since(start))
				}
				slices.Sort(single)

				for i := range rounds {
					start := time.Now()
					_, err := model.Mutation().Where(db.GTE("views", 0)).Update(t.Context(), entity.New().Set("views", 1000+i))
					require.NoError(t, err)
					bulk = append(bulk, time.Since(start))
				}
			}()
			first := bulk[0]
			slices.Sort(bulk)
			t.Logf("MEASURE %s versions %s: update median %s p95 %s, update of %d records first %s median %s", d.name, name,
				single[updates/2].Round(10*time.Microsecond), single[updates*95/100].Round(10*time.Microsecond),
				records, first.Round(time.Millisecond), bulk[rounds/2].Round(time.Millisecond))
			if name == "on" {
				for i := range 30 {
					turn.RLock()
					_, err := model.Mutation().Where(db.GTE("views", 0)).Update(t.Context(), entity.New().Set("views", 2000+i))
					turn.RUnlock()
					require.NoError(t, err)
				}
				t.Logf("MEASURE %s size with 30 versions: %s", d.name, a.size())
			}
		}
	})
}

// size also counts the records on SQLite, which only knows the size of the file.
func (i *instance) size() string {
	i.t.Helper()
	count, data, bytes := 0, 0, 0
	client := i.DB().DB()
	require.NoError(i.t, client.QueryRow("SELECT COUNT(*), SUM(size) FROM _content_versions").Scan(&count, &data))
	query := map[string]string{
		"sqlite":   "SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()",
		"mysql":    "SELECT data_length + index_length FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = '_content_versions'",
		"postgres": "SELECT pg_total_relation_size('_content_versions')",
	}[i.DB().Dialect()]
	if i.DB().Dialect() == "mysql" {
		i.exec("ANALYZE TABLE _content_versions")
	}
	if err := client.QueryRow(query).Scan(&bytes); err != nil {
		return fmt.Sprintf("%d versions, %d MB of data, size of the table unknown: %v", count, data>>20, err)
	}
	return fmt.Sprintf("%d versions, %.1f MB of data, %.1f MB in the database", count, float64(data)/(1<<20), float64(bytes)/(1<<20))
}
