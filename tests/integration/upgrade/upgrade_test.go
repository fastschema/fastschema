package upgrade

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tablesOfMigrations may get rows by an upgrade.
var tablesOfMigrations = []string{"fastschema_managed_objects", "migrations"}

// TestUpgrade starts the app with a database of the last version before v0.16: an
// admin, files and related posts and tags. The field "gone" and the relation "oldtags"
// of the posts were removed before the upgrade, their content is still in the database.
func TestUpgrade(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"MAIL", "AUTH", "STORAGE", "APP_DIR"} {
		t.Setenv(name, "")
	}
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "data"), 0o755))
	require.NoError(t, os.CopyFS(filepath.Join(dir, "data", "schemas"), os.DirFS(filepath.Join("testdata", "schemas"))))
	file := filepath.Join(dir, "data", "fastschema.db")
	old := u.Must(sql.Open("sqlite3", "file:"+filepath.ToSlash(file)))
	_, err := old.ExecContext(ctx, string(u.Must(os.ReadFile(filepath.Join("testdata", "before_v0.16.sql")))))
	require.NoError(t, err)
	before := content(t, old)
	require.NoError(t, old.Close())
	require.Len(t, before["posts"], 2)
	require.Len(t, before["oldposts_oldtags"], 1)

	start := func(mode string) (*fastschema.App, *logger.MockLogger) {
		log := logger.CreateMockLogger(true)
		app, err := fastschema.New(&fs.Config{
			Dir: u.Must(filepath.Rel(u.Must(os.Getwd()), dir)), HideResourcesInfo: true, Logger: log,
			DBConfig: &db.Config{Driver: "sqlite", Name: file, MigrationMode: mode},
		})
		require.NoError(t, err)
		return app, log
	}
	check := func(app *fastschema.App) {
		t.Helper()
		after := content(t, app.DB().DB())
		for table, rows := range before {
			if !slices.Contains(tablesOfMigrations, table) {
				assert.Equal(t, rows, after[table], table)
			}
		}
		posts, err := db.Builder[*entity.Entity](app.DB(), "post").
			Select("title", "cover.name", "gallery.name", "tags.name", "children.title").Order("title").Get(ctx)
		require.NoError(t, err)
		require.Len(t, posts, 2)
		assert.Equal(t, "a.png", posts[0].Get("cover").(*entity.Entity).Get("name"))
		assert.Len(t, posts[0].Get("gallery"), 2)
		assert.Len(t, posts[0].Get("tags"), 2)
		assert.Len(t, posts[0].Get("children"), 1)
		assert.Len(t, posts[1].Get("tags"), 1)
	}

	// The manual mode only tells what is missing.
	app, log := start("manual")
	check(app)
	assert.Equal(t, before, content(t, app.DB().DB()))
	warnings := ""
	for _, message := range log.Messages {
		if message.Type == "Warn" {
			warnings += message.String()
		}
	}
	assert.Regexp(t, "sessions.*family_id", warnings)
	require.NoError(t, app.Shutdown())

	app, _ = start("auto")
	check(app)
	upgraded := content(t, app.DB().DB())
	assert.Len(t, upgraded["migrations"], len(before["migrations"])+1)
	require.NoError(t, app.Shutdown())

	app, _ = start("auto")
	check(app)
	assert.Equal(t, upgraded, content(t, app.DB().DB()), "the second start changes nothing")
	require.NoError(t, app.Shutdown())
}

// content returns the values of all rows by table. Columns without a value are left
// out, because an upgrade may add some.
func content(t *testing.T, client *sql.DB) map[string][]string {
	t.Helper()
	query := func(query string) []string {
		rows, err := client.QueryContext(context.Background(), query)
		require.NoError(t, err)
		defer rows.Close()
		columns, err := rows.Columns()
		require.NoError(t, err)
		result := []string{}
		for rows.Next() {
			values, pointers := make([]any, len(columns)), make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			require.NoError(t, rows.Scan(pointers...))
			row := map[string]any{}
			for i, value := range values {
				if value != nil {
					row[columns[i]] = value
				}
			}
			result = append(result, fmt.Sprint(row))
		}
		require.NoError(t, rows.Err())
		sort.Strings(result)
		return result
	}

	tables := map[string][]string{}
	for _, row := range query("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'") {
		name := strings.TrimSuffix(strings.TrimPrefix(row, "map[name:"), "]")
		tables[name] = query(`SELECT * FROM "` + name + `"`)
	}
	return tables
}
