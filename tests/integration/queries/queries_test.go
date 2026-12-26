package queries

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var ctx = context.Background()

var schemas = map[string]string{
	"post": `{
		"name": "post", "namespace": "posts", "label_field": "title",
		"fields": [
			{"type": "string", "name": "title", "label": "Title", "sortable": true},
			{"type": "string", "name": "status", "label": "Status", "optional": true},
			{"type": "json", "name": "meta", "label": "Meta", "optional": true},
			{"type": "uuid", "name": "ref", "label": "Ref", "optional": true},
			{"type": "bool", "name": "public", "label": "Public", "optional": true},
			{"type": "int64", "name": "size", "label": "Size", "optional": true},
			{"type": "uint64", "name": "hash", "label": "Hash", "optional": true},
			{"type": "time", "name": "published_at", "label": "Published at", "optional": true, "sortable": true},
			{"type": "relation", "name": "tags", "label": "Tags", "optional": true,
				"relation": {"schema": "tag", "field": "posts", "type": "m2m", "owner": true}},
			{"type": "relation", "name": "category", "label": "Category", "optional": true,
				"relation": {"schema": "category", "field": "posts", "type": "o2m"}}
		]
	}`,
	"tag": `{
		"name": "tag", "namespace": "tags", "label_field": "name",
		"fields": [
			{"type": "string", "name": "name", "label": "Name", "sortable": true},
			{"type": "string", "name": "category", "label": "Category", "optional": true},
			{"type": "relation", "name": "posts", "label": "Posts", "optional": true,
				"relation": {"schema": "post", "field": "tags", "type": "m2m"}},
			{"type": "relation", "name": "groups", "label": "Groups", "optional": true,
				"relation": {"schema": "group", "field": "tags", "type": "m2m", "owner": true}}
		]
	}`,
	"group": `{
		"name": "group", "namespace": "groups", "label_field": "name",
		"fields": [
			{"type": "string", "name": "name", "label": "Name", "sortable": true},
			{"type": "relation", "name": "tags", "label": "Tags", "optional": true,
				"relation": {"schema": "tag", "field": "groups", "type": "m2m"}}
		]
	}`,
	"category": `{
		"name": "category", "namespace": "categories", "label_field": "name",
		"fields": [
			{"type": "string", "name": "name", "label": "Name", "sortable": true},
			{"type": "relation", "name": "posts", "label": "Posts", "optional": true,
				"relation": {"schema": "post", "field": "category", "type": "o2m", "owner": true}}
		]
	}`,
}

type createClient func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient

func TestSQLite(t *testing.T) {
	runTests(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
		return h.NewSQLiteClient(t, "sqlite", filepath.Join(t.TempDir(), "queries.db"), migrationDir, sb)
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

// database is a client with one group, two tags, two posts and a category:
// both posts have the first tag, which has the group.
type database struct {
	db.Client

	t                      *testing.T
	group, tag1, tag2      any
	category, post1, post2 any
}

func runTests(t *testing.T, create createClient) {
	builder := func(t *testing.T) *schema.Builder {
		dir := t.TempDir()
		for name, content := range schemas {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name+".json"), []byte(content), 0o600))
		}
		return u.Must(schema.NewBuilderFromDir(dir))
	}
	// The name of the database is created from the directory.
	migrationDir := filepath.Join(t.TempDir(), "queries", "data", "migrations")
	require.NoError(t, os.MkdirAll(migrationDir, 0o755))
	created := create(t, builder(t), migrationDir).C
	config := created.Config().Clone()
	config.LogQueries = false
	require.NoError(t, created.Close())

	open := func(t *testing.T, change func(*db.Config)) *database {
		config := config.Clone()
		if change != nil {
			change(config)
		}
		client, err := entdbadapter.NewClient(config, builder(t))
		require.NoError(t, err)
		t.Cleanup(func() { _ = client.Close() })
		return &database{Client: client}
	}
	reset := func(t *testing.T, d *database) *database {
		d.t = t
		for _, table := range []string{"posts_tags", "groups_tags", "posts", "tags", "groups", "categories"} {
			_, err := d.Exec(ctx, "DELETE FROM "+u.If(d.Dialect() == "mysql", "`"+table+"`", `"`+table+`"`))
			require.NoError(t, err)
		}

		d.group = d.create("group", `{"name": "group"}`)
		d.tag1 = d.create("tag", `{"name": "tag1", "category": "z", "groups": [{"id": "%v"}]}`, d.group)
		d.tag2 = d.create("tag", `{"name": "tag2", "category": "a"}`)
		d.category = d.create("category", `{"name": "category"}`)
		d.post1 = d.create("post", `{"title": "post1", "meta": {"list": []}, "public": true,
			"category": {"id": "%v"}, "tags": [{"id": "%v"}, {"id": "%v"}]}`, d.category, d.tag1, d.tag2)
		d.post2 = d.create("post", `{"title": "post2", "status": "b",
			"category": {"id": "%v"}, "tags": [{"id": "%v"}]}`, d.category, d.tag1)
		return d
	}

	client := open(t, nil)
	for name, test := range map[string]func(t *testing.T, d *database){
		"nested relations":  testNestedRelations,
		"limited relations": testLimitedRelations,
		"invalid columns":   testInvalidColumns,
		"relation filters":  testRelationFilters,
		"null values":       testNullValues,
		"boolean filters":   testBooleanFilters,
		"times":             testTimes,
		"large integers":    testLargeIntegers,
		"selected columns":  testSelectedColumns,
		"update relations":  testUpdateRelations,
	} {
		t.Run(name, func(t *testing.T) { test(t, reset(t, client)) })
	}
	t.Run("soft deletes", func(t *testing.T) {
		testSoftDeletes(t, reset(t, open(t, func(config *db.Config) { config.UseSoftDeletes = true })))
	})
}

func (d *database) model(name string) db.Model {
	d.t.Helper()
	model, err := d.Model(name)
	require.NoError(d.t, err)
	return model
}

func (d *database) create(name, format string, args ...any) any {
	d.t.Helper()
	id, err := d.model(name).CreateFromJSON(ctx, fmt.Sprintf(format, args...))
	require.NoError(d.t, err)
	return id
}

func (d *database) update(name string, id any, format string, args ...any) {
	d.t.Helper()
	data, err := entity.NewEntityFromJSON(fmt.Sprintf(format, args...))
	require.NoError(d.t, err)
	_, err = d.model(name).Mutation().Where(db.EQ("id", id)).Update(ctx, data)
	require.NoError(d.t, err)
}

func (d *database) get(query db.Querier) []*entity.Entity {
	d.t.Helper()
	entities, err := query.Get(ctx)
	require.NoError(d.t, err)
	return entities
}

// names returns the values of a field of the entities, or of a relation of them.
func names(value any, field string) []any {
	entities, _ := value.([]*entity.Entity)
	return u.Map(entities, func(e *entity.Entity) any { return e.Get(field) })
}

func testNestedRelations(t *testing.T, d *database) {
	for name, options := range map[string]db.RelationOptions{
		"all":            nil,
		"limited":        {"tags": {Limit: 5}},
		"limited nested": {"tags": {Limit: 5}, "tags.groups": {Limit: 5}},
	} {
		posts := d.get(d.model("post").Query().Select("title", "tags.name", "tags.groups.name").
			Order("title").WithRelationOptions(options))
		require.Len(t, posts, 2, name)
		assert.Equal(t, []any{"tag1", "tag2"}, names(posts[0].Get("tags"), "name"), name)
		assert.Equal(t, []any{"tag1"}, names(posts[1].Get("tags"), "name"), name)
		for _, post := range posts {
			tags := post.Get("tags").([]*entity.Entity)
			assert.Equal(t, []any{"group"}, names(tags[0].Get("groups"), "name"), name)
		}
	}
}

func testLimitedRelations(t *testing.T, d *database) {
	limited := func(option db.RelationOption, relation string, columns ...string) string {
		option.Limit = 1
		model := u.If(relation == "tags", "post", "category")
		query := d.model(model).Query().Select(columns...).WithRelationOptions(db.RelationOptions{relation: &option})
		if model == "post" {
			query = query.Where(db.EQ("title", "post1"))
		}
		return fmt.Sprint(names(d.get(query)[0].Get(relation), u.If(relation == "tags", "category", "status")))
	}

	// The relations can be sorted by a column that is not selected.
	assert.Equal(t, "[z]", limited(db.RelationOption{Sort: "name"}, "tags", "tags.category"))
	assert.Equal(t, "[a]", limited(db.RelationOption{Sort: "-name"}, "tags", "tags.category"))
	assert.Equal(t, "[b]", limited(db.RelationOption{Sort: "-title"}, "posts", "posts.status"))
	assert.Equal(t, "[<nil>]", limited(db.RelationOption{Sort: "title"}, "posts", "posts.status"))
	assert.Equal(t, "[a]", limited(db.RelationOption{Sort: "name", Offset: 1}, "tags", "tags.category"))

	// A limit does not change the values.
	for _, relation := range []string{"posts", "tags"} {
		model := u.If(relation == "tags", "post", "category")
		all := d.get(d.model(model).Query().Select(relation).WithRelationOptions(db.RelationOptions{relation: {Sort: "id"}}))
		some := d.get(d.model(model).Query().Select(relation).WithRelationOptions(db.RelationOptions{relation: {Sort: "id", Limit: 5}}))
		assert.Equal(t, u.Must(all[0].ToJSON()), u.Must(some[0].ToJSON()))
	}
}

func testInvalidColumns(t *testing.T, d *database) {
	for _, options := range []db.RelationOptions{nil, {"tags": {Limit: 1}}} {
		_, err := d.model("post").Query().Select("tags.unknown").WithRelationOptions(options).Get(ctx)
		require.ErrorContains(t, err, "unknown")
	}

	for _, predicate := range []*db.Predicate{
		db.EQ("title.name", "a"),
		db.EQ("tags.name.id", "a"),
		{Or: []*db.Predicate{{}}},
		{And: []*db.Predicate{{}, {Or: []*db.Predicate{{}}}}},
	} {
		_, err := d.model("post").Query(predicate).Get(ctx)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "syntax")

		// Conditions that are missing must not select all records.
		_, err = d.model("post").Mutation().Where(predicate).Delete(ctx)
		require.Error(t, err)
	}
	assert.Equal(t, 2, u.Must(d.model("post").Query().Count(ctx, nil)))
}

func testRelationFilters(t *testing.T, d *database) {
	// The posts also have a field with the name "category", which is a relation.
	posts := d.get(d.model("post").Query(db.EQ("tags.category", "a")))
	assert.Equal(t, []any{"post1"}, names(posts, "title"))

	// Without a field, the ID of the related record is compared.
	groups := d.get(d.model("group").Query(db.EQ("tags.posts", d.post2)))
	assert.Equal(t, []any{"group"}, names(groups, "name"))
}

func testNullValues(t *testing.T, d *database) {
	id := d.create("post", `{"title": "empty"}`)
	post, err := d.model("post").Query(db.EQ("id", id)).First(ctx)
	require.NoError(t, err)
	for _, field := range []string{"status", "meta", "public", "size", "hash", "published_at", "ref", "category_id"} {
		assert.Nil(t, post.Get(field), field)
	}
}

func testBooleanFilters(t *testing.T, d *database) {
	// post1 is public, and post2 has no value.
	d.create("post", `{"title": "post3", "public": false}`)

	for name, test := range map[string]struct {
		predicate *db.Predicate
		titles    []any
	}{
		"true":              {db.EQ("public", true), []any{"post1"}},
		"false":             {db.EQ("public", false), []any{"post3"}},
		"not true":          {db.NEQ("public", true), []any{"post3"}},
		"not false":         {db.NEQ("public", false), []any{"post1"}},
		"without a value":   {db.Null("public", true), []any{"post2"}},
		"with an or":        {db.Or(db.EQ("public", true), db.Null("public", true)), []any{"post1", "post2"}},
		"with another one":  {db.And(db.EQ("public", false), db.EQ("title", "post1")), []any{}},
		"in a list of both": {db.In("public", []any{true, false}), []any{"post1", "post3"}},
	} {
		posts := d.get(d.model("post").Query(test.predicate).Order("title"))
		assert.Equal(t, test.titles, names(posts, "title"), name)
		count, err := d.model("post").Query(test.predicate).Count(ctx)
		require.NoError(t, err)
		assert.Equal(t, len(test.titles), count, name)
	}
}

func testSelectedColumns(t *testing.T, d *database) {
	posts := d.get(d.model("post").Query().Select("id").Order("title"))
	assert.Equal(t, []string{"id"}, posts[0].Keys())

	// The column of a removed field stays in the table.
	_, err := d.Exec(ctx, "ALTER TABLE tags ADD COLUMN removed varchar(10)")
	require.NoError(t, err)
	assert.NotContains(t, d.get(d.model("tag").Query())[0].Keys(), "removed")
	_, err = d.Exec(ctx, "ALTER TABLE tags DROP COLUMN removed")
	require.NoError(t, err)
}

func testUpdateRelations(t *testing.T, d *database) {
	tags := func() []any {
		posts := d.get(d.model("post").Query(db.EQ("id", d.post1)).Select("tags.name").
			WithRelationOptions(db.RelationOptions{"tags": {Sort: "name"}}))
		return names(posts[0].Get("tags"), "name")
	}

	// An empty list changes nothing.
	d.update("post", d.post1, `{"tags": {"$clear": [], "$add": []}}`)
	d.update("post", d.post1, `{"$clear": {"tags": []}, "$add": {"tags": []}}`)
	assert.Equal(t, []any{"tag1", "tag2"}, tags())
	d.update("post", d.post1, `{"tags": {"$clear": [{"id": "%v"}], "$add": []}}`, d.tag1)
	assert.Equal(t, []any{"tag2"}, tags())
	d.update("post", d.post1, `{"tags": {"$clear": [], "$add": [{"id": "%v"}]}}`, d.tag1)
	assert.Equal(t, []any{"tag1", "tag2"}, tags())
}

func testSoftDeletes(t *testing.T, d *database) {
	_, err := d.model("tag").Mutation().Where(db.EQ("id", d.tag1)).Delete(ctx)
	require.NoError(t, err)

	for _, limit := range []uint{0, 5} {
		posts := d.get(d.model("post").Query().Select("tags.name").Order("title").
			WithRelationOptions(db.RelationOptions{"tags": {Limit: limit}}))
		assert.Equal(t, []any{"tag2"}, names(posts[0].Get("tags"), "name"), "limit %d", limit)
		assert.Empty(t, posts[1].Get("tags"), "limit %d", limit)
	}

	assert.Equal(t, []any{"tag1"}, names(d.get(d.model("tag").Query().OnlyTrashed()), "name"))
	assert.Equal(t, []any{"tag1"}, names(d.get(d.model("tag").Query().WithTrashed().OnlyTrashed()), "name"))
	assert.Len(t, d.get(d.model("tag").Query().WithTrashed()), 2)

	// Filters do not find records by a deleted one that the result does not have.
	titles := func(predicates ...*db.Predicate) []any {
		return names(d.get(d.model("post").Query(predicates...).Order("title")), "title")
	}
	all := titles()
	require.Len(t, all, 2)
	assert.Empty(t, titles(db.EQ("tags.name", "tag1")))
	assert.Empty(t, titles(db.EQ("tags.groups.name", "group")), "only the deleted tag has a group")
	assert.Equal(t, all[:1], titles(db.EQ("tags.name", "tag2")))
	assert.Equal(t, all, titles(db.NEQ("tags.name", "tag1")))
	assert.Equal(t, all, titles(db.Null("tags.deleted_at", false)))

	// Changes do not touch them, also not the time of the deletion.
	deletedAt := func() any { return d.get(d.model("tag").Query().OnlyTrashed())[0].Get("deleted_at") }
	_, err = d.Exec(ctx, "UPDATE tags SET deleted_at = '2024-01-01 00:00:00' WHERE deleted_at IS NOT NULL")
	require.NoError(t, err)
	before := deletedAt()
	affected, err := d.model("tag").Mutation().Where(db.EQ("id", d.tag1)).Delete(ctx)
	require.NoError(t, err)
	assert.Zero(t, affected)
	affected, err = d.model("tag").Mutation().Where(db.EQ("id", d.tag1)).Update(ctx, entity.New().Set("name", "changed"))
	require.NoError(t, err)
	assert.Zero(t, affected)
	affected, err = d.model("tag").Mutation().Update(ctx, entity.New().Set("name", "tag2"))
	require.NoError(t, err)
	assert.Equal(t, 1, affected)
	assert.Equal(t, before, deletedAt())
	assert.Equal(t, []any{"tag1"}, names(d.get(d.model("tag").Query().OnlyTrashed()), "name"))

	// They can be changed on purpose, and restored.
	affected, err = d.model("tag").Mutation().Where(db.Null("deleted_at", false)).Update(ctx, entity.New().Set("name", "trash"))
	require.NoError(t, err)
	assert.Equal(t, 1, affected)
	d.update("tag", d.tag1, `{"deleted_at": null}`)
	assert.Equal(t, all, titles(db.EQ("tags.name", "trash")))
}

func testTimes(t *testing.T, d *database) {
	for i, value := range []any{
		"2024-01-01T10:00:00+07:00", // 03:00 UTC
		"2024-01-01 04:00:00",
		"2024-01-01T05:00:00Z",
		time.Date(2024, 1, 1, 13, 0, 0, 0, time.FixedZone("", 7*60*60)), // 06:00 UTC
	} {
		_, err := d.model("post").Create(ctx, entity.New().Set("title", fmt.Sprint(i+3)).Set("published_at", value))
		require.NoError(t, err)
	}

	hours := func(filter string) []any {
		predicates, err := db.CreatePredicatesFromFilterObject(d.SchemaBuilder(), d.model("post").Schema(), filter)
		require.NoError(t, err)
		posts := d.get(d.model("post").Query(predicates...).Order("published_at"))
		for _, post := range posts {
			hour := post.Get("published_at").(time.Time).UTC().Hour()
			assert.Equal(t, post.Get("title"), fmt.Sprint(hour))
		}
		return names(posts, "title")
	}
	assert.Equal(t, []any{"3", "4", "5", "6"}, hours(`{"published_at": {"$null": false}}`))
	assert.Equal(t, []any{"3"}, hours(`{"published_at": "2024-01-01T10:00:00+07:00"}`))
	assert.Equal(t, []any{"3"}, hours(`{"published_at": "2024-01-01 03:00:00"}`))
	assert.Equal(t, []any{"5", "6"}, hours(`{"published_at": {"$gte": "2024-01-01T12:00:00+07:00"}}`))
	assert.Equal(t, []any{"3"}, hours(`{"published_at": {"$lt": "2024-01-01T04:00:00Z"}}`))
	assert.Equal(t, []any{"4", "6"}, hours(`{"published_at": {"$in": ["2024-01-01T04:00:00Z", "2024-01-01T13:00:00+07:00"]}}`))

	// The database sets these times, which have another format in SQLite.
	d.update("post", d.post1, `{"title": "changed"}`)
	post, err := d.model("post").Query(db.EQ("id", d.post1)).First(ctx)
	require.NoError(t, err)
	for _, field := range []string{"created_at", "updated_at"} {
		value := post.Get(field).(time.Time)
		assert.WithinDuration(t, time.Now(), value, time.Minute)
		count := func(predicate *db.Predicate) int {
			return u.Must(d.model("post").Query(db.EQ("id", d.post1), predicate).Count(ctx, nil))
		}
		assert.Equal(t, 1, count(db.GT(field, value.Add(-2*time.Second))))
		assert.Equal(t, 0, count(db.LT(field, value.Add(-2*time.Second).Format(time.RFC3339))))
		assert.Equal(t, 1, count(db.LT(field, value.Add(2*time.Second))))
		assert.Equal(t, 1, count(db.EQ(field, value)))
	}

	// A value that is not a time must not be stored: the record could not be read again.
	_, err = d.model("post").Create(ctx, entity.New().Set("title", "invalid").Set("published_at", "invalid"))
	require.Error(t, err)
}

func testLargeIntegers(t *testing.T, d *database) {
	d.update("post", d.post1, `{"size": -9223372036854775807, "hash": 9223372036854775807, "meta": {"id": 9007199254740993}}`)
	post, err := d.model("post").Query(db.EQ("id", d.post1)).First(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(-9223372036854775807), post.Get("size"))
	assert.Equal(t, uint64(9223372036854775807), post.Get("hash"))
	assert.Equal(t, map[string]any{"id": int64(9007199254740993)}, post.Get("meta"))

	// Only MySQL has unsigned integers. The others refuse the value.
	data := entity.New().Set("hash", uint64(18446744073709551615))
	_, err = d.model("post").Mutation().Where(db.EQ("id", d.post1)).Update(ctx, data)
	if d.Dialect() != "mysql" {
		require.Error(t, err)
		return
	}
	require.NoError(t, err)
	post, err = d.model("post").Query(db.EQ("id", d.post1)).First(ctx)
	require.NoError(t, err)
	assert.Equal(t, uint64(18446744073709551615), post.Get("hash"))
}
