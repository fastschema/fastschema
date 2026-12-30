package contentversion

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const (
	measuredRecords  = 1000
	measuredVersions = 30
)

// TestMeasure prints what versions cost. It only runs with MEASURE_VERSIONS=1. The schemas
// with and without versions take turns, so that a busy machine slows down both of them.
func TestMeasure(t *testing.T) {
	if os.Getenv("MEASURE_VERSIONS") == "" {
		t.Skip("set MEASURE_VERSIONS=1 to measure")
	}

	const updates, rounds = 100, 3
	note := strings.Replace(noteSchema, `{"keep": 5}`, fmt.Sprintf(`{"keep": %d}`, measuredVersions), 1)
	plain := `{"name": "plain", "namespace": "plains", "label_field": "title", "fields": [
		{"type": "string", "name": "title", "label": "Title"},
		{"type": "text", "name": "body", "label": "Body", "optional": true},
		{"type": "int", "name": "views", "label": "Views", "optional": true}
	]}`
	onDatabases(t, func(t *testing.T, d *target) {
		a := d.start(t, appDir(t, map[string]string{"note": note, "tag": tagSchema, "plain": plain}))
		names := []string{"plain", "note"}
		ids := map[string][]any{}
		for _, name := range names {
			ids[name] = a.fill(name)
		}
		update := func(name string, where *db.Predicate, views int) time.Duration {
			model, err := a.DB().Model(name)
			require.NoError(t, err)
			start := time.Now()
			_, err = model.Mutation().Where(where).Update(t.Context(), entity.New().Set("views", views))
			require.NoError(t, err)
			return time.Since(start)
		}

		single, bulk := map[string][]time.Duration{}, map[string][]time.Duration{}
		for i := range updates {
			for _, name := range names {
				single[name] = append(single[name], update(name, db.EQ("id", ids[name][i]), i+1))
			}
		}
		for i := range rounds {
			for _, name := range names {
				bulk[name] = append(bulk[name], update(name, db.GTE("views", 0), 1000+i))
			}
		}
		for _, name := range names {
			total := time.Duration(0)
			for _, duration := range single[name] {
				total += duration
			}
			slices.Sort(single[name])
			slices.Sort(bulk[name])
			t.Logf("MEASURE %s %s: update median %s average %s, update of %d records fastest %s median %s", d.name,
				map[string]string{"plain": "without versions", "note": "with versions"}[name],
				single[name][updates/2].Round(10*time.Microsecond), (total / updates).Round(10*time.Microsecond), measuredRecords,
				bulk[name][0].Round(time.Millisecond), bulk[name][rounds/2].Round(time.Millisecond))
		}
		t.Logf("MEASURE %s size: %s", d.name, a.size())
	})
}

// fill creates the records, each with about 2 KB.
func (i *instance) fill(name string) []any {
	i.t.Helper()
	model, err := i.DB().Model(name)
	require.NoError(i.t, err)
	ids, errs := make([]any, measuredRecords), make([]error, measuredRecords)
	body := strings.Repeat("A sentence of the text. ", 80)
	next, group := make(chan int), sync.WaitGroup{}
	for range 4 {
		group.Go(func() {
			for n := range next {
				ids[n], errs[n] = model.Create(i.t.Context(), entity.New().Set("title", fmt.Sprint(n)).Set("body", body).Set("views", 0))
			}
		})
	}
	for n := range measuredRecords {
		next <- n
	}
	close(next)
	group.Wait()
	for _, err := range errs {
		require.NoError(i.t, err)
	}

	return ids
}

// size fills the table with copies of the first versions, until each record has as many as are
// kept. This is faster than so many updates, and the rows are the same. SQLite only knows the size
// of the file, so there it is what the file grows by.
func (i *instance) size() string {
	i.t.Helper()
	client := i.DB().DB()
	query := map[string]string{
		dialect.SQLite:   "SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()",
		dialect.MySQL:    "SELECT data_length + index_length FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = '_content_versions'",
		dialect.Postgres: "SELECT pg_total_relation_size('_content_versions')",
	}[i.DB().Dialect()]
	number := func(query string) (value int) {
		i.t.Helper()
		require.NoError(i.t, client.QueryRow(query).Scan(&value))
		return value
	}

	versions := i.firstVersions()
	i.exec("DELETE FROM _content_versions")
	before := 0
	if i.DB().Dialect() == dialect.SQLite {
		i.exec("VACUUM")
		before = number(query)
	}
	i.addVersions(versions)
	if i.DB().Dialect() == dialect.MySQL {
		i.exec("ANALYZE TABLE _content_versions")
	}

	return fmt.Sprintf("%d versions, %.1f MB of data, %.1f MB in the database", number("SELECT COUNT(*) FROM _content_versions"),
		float64(number("SELECT SUM(size) FROM _content_versions"))/(1<<20), float64(number(query)-before)/(1<<20))
}

type storedVersion struct {
	record, data, hash string
	size               int
}

func (i *instance) firstVersions() (versions []storedVersion) {
	i.t.Helper()
	rows, err := i.DB().DB().Query("SELECT record_id, data, hash, size FROM _content_versions WHERE number = 1")
	require.NoError(i.t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		v := storedVersion{}
		require.NoError(i.t, rows.Scan(&v.record, &v.data, &v.hash, &v.size))
		versions = append(versions, v)
	}
	require.NoError(i.t, rows.Err())
	require.Len(i.t, versions, measuredRecords)

	return versions
}

func (i *instance) addVersions(versions []storedVersion) {
	i.t.Helper()
	tx, err := i.DB().DB().Begin()
	require.NoError(i.t, err)
	defer func() { _ = tx.Rollback() }()
	actor, created := uuid.New(), time.Now().UTC()
	for number := range measuredVersions {
		for chunk := range slices.Chunk(versions, 100) {
			statement := sql.Dialect(i.DB().Dialect()).Insert("_content_versions").Columns("id", "table_name", "record_id", "number",
				"action", "draft", "restored_from", "actor_id", "actor_type", "size", "hash", "created_at", "not_stored", "data")
			for _, v := range chunk {
				statement.Values(uuid.Must(uuid.NewV7()), "notes", v.record, number+1, "update", false, 0, actor, "user", v.size, v.hash, created, "", v.data)
			}
			query, args := statement.Query()
			_, err := tx.Exec(query, args...)
			require.NoError(i.t, err)
		}
	}
	require.NoError(i.t, tx.Commit())
}
