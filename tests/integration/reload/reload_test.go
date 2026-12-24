package reload

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	schemaservice "github.com/fastschema/fastschema/services/schema"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type createClient func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient

func TestSQLite(t *testing.T) {
	runTests(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
		return h.NewSQLiteClient(t, "sqlite", filepath.Join(t.TempDir(), "reload.db"), migrationDir, sb)
	})
}

func TestMySQL(t *testing.T) {
	for _, cfg := range h.MysqlConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			runTests(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewMySQLClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

func TestPostgres(t *testing.T) {
	for _, cfg := range h.PostgresConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			runTests(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewPostgresClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

const categorySchema = `{
	"name": "category", "namespace": "categories", "label_field": "name",
	"fields": [
		{"type": "string", "name": "name", "label": "Name"},
		{"type": "relation", "name": "posts", "label": "Posts", "optional": true,
			"relation": {"schema": "post", "field": "category", "type": "o2m", "owner": true}}
	]
}`

const tagSchema = `{
	"name": "tag", "namespace": "tags", "label_field": "name",
	"fields": [
		{"type": "string", "name": "name", "label": "Name"},
		{"type": "relation", "name": "posts", "label": "Posts", "optional": true,
			"relation": {"schema": "post", "field": "tags", "type": "m2m"}}
	]
}`

const postSchema = `{
	"name": "post", "namespace": "posts", "label_field": "title",
	"fields": [
		{"type": "string", "name": "title", "label": "Title", "unique": true, "sortable": true},
		{"type": "string", "name": "note", "label": "Note", "optional": true},
		{"type": "int", "name": "rank", "label": "Rank", "optional": true},
		{"type": "relation", "name": "category", "label": "Category", "optional": true,
			"relation": {"schema": "category", "field": "posts", "type": "o2m"}},
		{"type": "relation", "name": "tags", "label": "Tags", "optional": true,
			"relation": {"schema": "tag", "field": "posts", "type": "m2m", "owner": true}}
	]
}`

// counterSchema has no relations. A transaction that changes a table also locks the
// structure of the tables that its foreign keys connect in MySQL 8, so that a change
// of them waits for the transaction.
const counterSchema = `{
	"name": "counter", "namespace": "counters", "label_field": "name",
	"fields": [{"type": "string", "name": "name", "label": "Name"}]
}`

type updateContext struct {
	fs.Context

	ctx  context.Context
	name string
}

func (c *updateContext) Arg(string, ...string) string { return c.name }
func (c *updateContext) Value(key any) any            { return c.ctx.Value(key) }
func (c *updateContext) Done() <-chan struct{}        { return nil }
func (c *updateContext) Err() error                   { return nil }
func (c *updateContext) TraceID() string              { return "" }
func (c *updateContext) User() *fs.User               { return nil }
func (c *updateContext) Deadline() (time.Time, bool)  { return time.Time{}, false }

func newApp(t *testing.T, create createClient) *fastschema.App {
	t.Helper()
	for _, name := range []string{"MAIL", "AUTH", "STORAGE", "APP_DIR"} {
		t.Setenv(name, "")
	}
	created := create(t, u.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...)), t.TempDir()).C
	config := created.Config().Clone()
	require.NoError(t, created.Close())
	config.LogQueries, config.MigrationDir = false, ""

	dir := t.TempDir()
	schemas := filepath.Join(dir, "data", "schemas")
	require.NoError(t, os.MkdirAll(schemas, 0o755))
	for name, content := range map[string]string{
		"category": categorySchema, "tag": tagSchema, "post": postSchema, "counter": counterSchema,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(schemas, name+".json"), []byte(content), 0o600))
	}

	app, err := fastschema.New(&fs.Config{
		Dir: u.Must(filepath.Rel(u.Must(os.Getwd()), dir)), DBConfig: config, HideResourcesInfo: true, Logger: logger.CreateMockLogger(true),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = app.Shutdown() })
	return app
}

// update saves the post schema like the API does. change gets its current JSON.
func update(app *fastschema.App, change func(post fs.Map), renames ...*db.RenameItem) error {
	current := u.Must(app.SchemaBuilder().Schema("post"))
	post := fs.Map{}
	if err := json.Unmarshal(u.Must(os.ReadFile(filepath.Join(app.SchemaBuilder().Dir(), current.Name+".json"))), &post); err != nil {
		return err
	}
	change(post)
	data := &schemaservice.SchemaUpdateData{RenameFields: renames}
	if err := json.Unmarshal(u.Must(json.Marshal(fs.Map{"schema": post})), data); err != nil {
		return err
	}
	_, err := app.Services().Schema().Update(&updateContext{ctx: context.Background(), name: "post"}, data)
	return err
}

func rename(from, to string) (func(post fs.Map), *db.RenameItem) {
	return func(post fs.Map) {
		for _, field := range post["fields"].([]any) {
			if field := field.(map[string]any); field["name"] == from {
				field["name"] = to
			}
		}
	}, &db.RenameItem{From: from, To: to}
}

func runTests(t *testing.T, create createClient) {
	ctx := context.Background()
	builder := func(app *fastschema.App, name string) *db.QueryBuilder[*entity.Entity] {
		return db.Builder[*entity.Entity](app.DB(), name)
	}
	seed := func(t *testing.T, app *fastschema.App) {
		category, err := builder(app, "category").Create(ctx, entity.New().Set("name", "news"))
		require.NoError(t, err)
		tag, err := builder(app, "tag").Create(ctx, entity.New().Set("name", "go"))
		require.NoError(t, err)
		_, err = builder(app, "post").Create(ctx, entity.New().
			Set("title", "hello").Set("note", "kept").Set("rank", 7).
			Set("category", entity.New(category.ID())).
			Set("tags", []*entity.Entity{entity.New(tag.ID())}))
		require.NoError(t, err)
	}

	t.Run("renames keep the data", func(t *testing.T) {
		app := newApp(t, create)
		seed(t, app)

		// Each step also has to work on the result of the previous ones.
		post := func() *entity.Entity {
			fields := []string{}
			for _, field := range u.Must(app.SchemaBuilder().Schema("post")).Fields {
				fields = append(fields, field.Name)
			}
			posts, err := builder(app, "post").Select(fields...).Get(ctx)
			require.NoError(t, err)
			require.Len(t, posts, 1)
			return posts[0]
		}
		for _, name := range [][2]string{{"note", "remark"}, {"title", "headline"}, {"category", "section"}, {"tags", "labels"}} {
			change, item := rename(name[0], name[1])
			require.NoError(t, update(app, func(post fs.Map) {
				change(post)
				if post["label_field"] == name[0] {
					post["label_field"] = name[1]
				}
			}, item), name[1])
			assert.NotNil(t, post().Get(name[1]), name[1])
		}
		require.NoError(t, update(app, func(post fs.Map) { post["namespace"] = "articles" }))

		row := post()
		assert.Equal(t, "kept", row.Get("remark"))
		assert.Equal(t, "hello", row.Get("headline"))
		assert.Equal(t, "news", row.Get("section").(*entity.Entity).Get("name"))
		assert.Equal(t, "go", row.Get("labels").([]*entity.Entity)[0].Get("name"))

		// The new name has the unique index of the old one.
		_, err := builder(app, "post").Create(ctx, entity.New().Set("headline", "hello"))
		assert.Error(t, err)
		_, err = builder(app, "post").Create(ctx, entity.New().Set("headline", "other"))
		assert.NoError(t, err)

		// Nothing is left to do for the next start.
		require.NoError(t, app.Reload(ctx, nil))
		posts, err := builder(app, "post").Order("headline").Get(ctx)
		require.NoError(t, err)
		require.Len(t, posts, 2)
		assert.Equal(t, "hello", posts[0].Get("headline"))
	})

	t.Run("a failed change gives the old names back", func(t *testing.T) {
		app := newApp(t, create)
		seed(t, app)
		_, err := builder(app, "post").Create(ctx, entity.New().Set("title", "second").Set("note", "kept"))
		require.NoError(t, err)

		change, item := rename("note", "remark")
		require.Error(t, update(app, func(post fs.Map) {
			change(post)
			for _, field := range post["fields"].([]any) {
				if field := field.(map[string]any); field["name"] == "remark" {
					field["unique"] = true // The values are not.
				}
			}
		}, item))
		posts, err := builder(app, "post").Select("title", "note").Order("title").Get(ctx)
		require.NoError(t, err)
		require.Len(t, posts, 2)
		assert.Equal(t, "kept", posts[0].Get("note"))
	})

	t.Run("a removed relation does not give its links to a new one", func(t *testing.T) {
		app := newApp(t, create)
		seed(t, app)
		tags := func(post fs.Map) (int, fs.Map) {
			for i, field := range post["fields"].([]any) {
				if field := field.(map[string]any); field["name"] == "tags" {
					return i, field
				}
			}
			return -1, nil
		}
		var removed fs.Map
		remove := func(post fs.Map) {
			i, field := tags(post)
			removed = field
			post["fields"] = slices.Delete(post["fields"].([]any), i, i+1)
		}
		add := func(relationType string) func(post fs.Map) {
			return func(post fs.Map) {
				relation := removed["relation"].(map[string]any)
				relation["type"], relation["owner"] = relationType, relationType == "m2m"
				post["fields"] = append(post["fields"].([]any), removed)
			}
		}
		linked := func() any {
			t.Helper()
			posts, err := builder(app, "post").Select("title", "tags").Get(ctx)
			require.NoError(t, err)
			require.Len(t, posts, 1)
			return posts[0].Get("tags")
		}
		link := func() {
			t.Helper()
			tag, err := builder(app, "tag").Create(ctx, entity.New().Set("name", "new"))
			require.NoError(t, err)
			_, err = builder(app, "post").Update(ctx, entity.New().Set("tags", []*entity.Entity{entity.New(tag.ID())}))
			require.NoError(t, err)
			require.NotEmpty(t, linked())
		}
		links := func(table string) int {
			t.Helper()
			rows, err := app.DB().Query(ctx, "SELECT * FROM "+table)
			require.NoError(t, err)
			return len(rows)
		}
		require.Len(t, linked(), 1)

		// Other changes keep the links.
		require.NoError(t, update(app, func(post fs.Map) {
			_, field := tags(post)
			field["label"] = "Labels"
		}))
		require.Len(t, linked(), 1)

		require.NoError(t, update(app, remove))
		assert.Equal(t, 1, links("posts_tags_old_1"), "the links are kept in another table")
		require.NoError(t, app.Reload(ctx, nil))
		require.NoError(t, update(app, add("m2m")))
		assert.Empty(t, linked())
		link()

		// It works again, and also if the new relation has another type.
		require.NoError(t, update(app, remove))
		assert.Equal(t, 1, links("posts_tags_old_1"))
		assert.Equal(t, 1, links("posts_tags_old_2"))
		require.NoError(t, update(app, add("o2m")))
		assert.Nil(t, linked())
		require.NoError(t, update(app, remove))
		require.NoError(t, update(app, add("m2m")))
		assert.Empty(t, linked())
		link()
		assert.Equal(t, 1, links("posts_tags"))

		// A failed change gives the table its name back.
		_, err := builder(app, "post").Create(ctx, entity.New().Set("title", "second").Set("note", "same"))
		require.NoError(t, err)
		_, err = builder(app, "post").Create(ctx, entity.New().Set("title", "third").Set("note", "same"))
		require.NoError(t, err)
		require.Error(t, update(app, func(post fs.Map) {
			remove(post)
			for _, field := range post["fields"].([]any) {
				if field := field.(map[string]any); field["name"] == "note" {
					field["unique"] = true // The values are not.
				}
			}
		}))
		assert.Equal(t, 1, links("posts_tags"))
	})

	t.Run("replacing a table keeps the rows that refer to it", func(t *testing.T) {
		app := newApp(t, create)
		seed(t, app)
		// The migration must not depend on which connection of the pool it gets.
		conns := []*sql.Conn{}
		for range 4 {
			conns = append(conns, u.Must(app.DB().DB().Conn(ctx)))
		}
		for _, conn := range conns {
			// PostgreSQL connections remember the columns of the result.
			rows, err := conn.QueryContext(ctx, "SELECT * FROM posts")
			require.NoError(t, err)
			require.NoError(t, rows.Close())
		}
		for _, conn := range conns {
			require.NoError(t, conn.Close())
		}
		done := make(chan struct{})
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-done:
						return
					default:
						if conn, err := app.DB().DB().Conn(ctx); assert.NoError(t, err) {
							time.Sleep(time.Millisecond)
							assert.NoError(t, conn.Close())
						}
					}
				}
			}()
		}

		if app.DB().Dialect() == "sqlite3" {
			// Every statement gets another connection.
			app.DB().DB().SetMaxIdleConns(-1)
		}

		// SQLite replaces the table when the type of a column changes.
		require.NoError(t, update(app, func(post fs.Map) {
			for _, field := range post["fields"].([]any) {
				if field := field.(map[string]any); field["name"] == "rank" {
					field["type"] = "string"
				}
			}
			post["fields"] = append(post["fields"].([]any), fs.Map{"type": "int", "name": "n", "label": "N", "optional": true})
		}))
		close(done)
		wg.Wait()
		for range 4 {
			_, err := app.DB().Query(ctx, "SELECT * FROM posts")
			require.NoError(t, err)
		}
		posts, err := builder(app, "post").Select("rank", "tags", "category").Get(ctx)
		require.NoError(t, err)
		require.Len(t, posts, 1)
		assert.Equal(t, "7", posts[0].Get("rank"))
		assert.Len(t, posts[0].Get("tags"), 1)
		assert.NotNil(t, posts[0].Get("category"))
	})

	t.Run("running requests", func(t *testing.T) {
		app := newApp(t, create)
		seed(t, app)
		_, err := builder(app, "counter").Create(ctx, entity.New().Set("name", "before"))
		require.NoError(t, err)
		old := app.DB()
		tx, err := old.Tx(ctx)
		require.NoError(t, err)
		// SQLite cannot change a table while it is used, so it only gets requests
		// after the reload.
		server := old.Dialect() != "sqlite3"
		if server {
			_, err = tx.Exec(ctx, "UPDATE counters SET name = 'in transaction'")
			require.NoError(t, err)
		}

		var stop, failed, passed atomic.Int64
		var wg sync.WaitGroup
		for i := range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for !server && stop.Load() == 0 {
					time.Sleep(time.Millisecond)
				}
				for passed.Load()+failed.Load() == 0 || stop.Load() == 0 {
					// A request may keep the client it started with.
					client := old
					if i%2 == 0 {
						client = app.DB()
					}
					if _, err := db.Builder[*entity.Entity](client, "category").Select("name").Get(ctx); err != nil {
						if failed.Add(1) == 1 {
							t.Log(err)
						}
						continue
					}
					passed.Add(1)
				}
			}()
		}

		for i := range 3 {
			require.NoError(t, update(app, func(post fs.Map) {
				post["fields"] = append(post["fields"].([]any), fs.Map{
					"type": "string", "name": "extra" + string(rune('a'+i)), "label": "Extra", "optional": true,
				})
			}))
		}
		stop.Store(1)
		wg.Wait()
		assert.Zero(t, failed.Load(), "failed queries")
		assert.Positive(t, passed.Load())
		assert.NoError(t, tx.Commit())
		if server {
			counter, err := builder(app, "counter").First(ctx)
			require.NoError(t, err)
			assert.Equal(t, "in transaction", counter.Get("name"))
		}
		_, err = builder(app, "post").Select("extrac").Get(ctx)
		assert.NoError(t, err)
	})

	t.Run("a failed reload keeps the app running", func(t *testing.T) {
		app := newApp(t, create)
		seed(t, app)
		require.Error(t, app.Reload(ctx, &db.Changes{RenameTables: []*db.RenameItem{{From: "missing", To: "new"}}}))
		_, err := builder(app, "post").Get(ctx)
		assert.NoError(t, err)
	})
}
