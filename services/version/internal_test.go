package versionservice

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Large records are read in smaller groups, also if only their versions tell the size.
func TestGroups(t *testing.T) {
	ids := make([]any, 1200)
	for i := range ids {
		ids[i] = i
	}
	sizes := func(size func(id int) int64) (known map[string]*fs.ContentVersion) {
		known = map[string]*fs.ContentVersion{}
		for i := range ids {
			known[RecordKey(i)] = &fs.ContentVersion{Size: size(i)}
		}
		return known
	}
	read := func(known map[string]*fs.ContentVersion, size func(id int) int64) (groups []int) {
		seen := []any{}
		for group, done := range inGroups(ids, known) {
			total := int64(0)
			for _, id := range group {
				total += size(id.(int))
			}
			done(total)
			seen, groups = append(seen, group...), append(groups, len(group))
		}
		require.Equal(t, ids, seen)
		return groups
	}

	small := func(int) int64 { return 100 }
	assert.Equal(t, []int{firstReadSize, 4 * firstReadSize, 16 * firstReadSize, readSize, 1200 - 21*firstReadSize - readSize}, read(nil, small))
	large := func(int) int64 { return 1 << 20 }
	for _, count := range read(nil, large)[1:] {
		assert.LessOrEqual(t, count, maxReadBytes>>20)
	}
	mixed := func(id int) int64 {
		if id < 600 {
			return 10
		}
		return 1 << 20
	}
	for _, count := range read(sizes(mixed), mixed)[4:] {
		assert.LessOrEqual(t, count, maxReadBytes>>20)
	}
}

type testApp struct{ client db.Client }

func (a *testApp) DB() db.Client         { return a.client }
func (a *testApp) Logger() logger.Logger { return logger.CreateMockLogger(true) }

// interrupted is a client that does something right before a query.
type interrupted struct {
	entdbadapter.EntAdapter
	before func(query string)
}

type interruptedDriver struct {
	dialect.Driver
	before func(query string)
}

func (c *interrupted) Driver() dialect.Driver {
	return &interruptedDriver{c.EntAdapter.Driver(), c.before}
}

func (d *interruptedDriver) Query(ctx context.Context, query string, args, v any) error {
	d.before(query)
	return d.Driver.Query(ctx, query, args, v)
}

// A key can be used again while the cleanup looks for the records that are gone.
func TestCleanupWhileAKeyIsUsedAgain(t *testing.T) {
	word, err := schema.NewSchemaFromJSON(`{"name": "word", "namespace": "words", "label_field": "title", "primary_field": "slug", "versions": {},
		"fields": [{"type": "string", "name": "slug", "label": "Slug", "unique": true}, {"type": "string", "name": "title", "label": "Title"}]}`)
	require.NoError(t, err)
	builder, err := schema.NewBuilderFromSchemas("", map[string]*schema.Schema{"word": word}, fs.SystemSchemaTypes...)
	require.NoError(t, err)
	hooks := &db.Hooks{}
	client, err := entdbadapter.NewClient(&db.Config{
		Driver: "sqlite", Name: filepath.Join(t.TempDir(), "test.db"), MigrationDir: t.TempDir(), Hooks: func() *db.Hooks { return hooks },
	}, builder)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	vs := New(&testApp{client})
	vs.Configure(&fs.ContentConfig{}, nil)
	hooks.Preparers = []db.MutationPreparer{vs}

	create := func(slug, title string) {
		model, err := client.Model("word")
		require.NoError(t, err)
		_, err = model.Create(t.Context(), entity.New().Set("slug", slug).Set("title", title))
		require.NoError(t, err)
	}
	create("other", "The cleanup does nothing in a table without records.")
	create("home", "old")
	_, err = client.Exec(t.Context(), "DELETE FROM words WHERE slug = 'home'")
	require.NoError(t, err)

	// The key is used again before the look for the record, and between its two looks.
	for _, moment := range []string{"FROM `words`", "`id`, `record_id` FROM"} {
		again := false
		wrapped := &interrupted{client.(entdbadapter.EntAdapter), func(query string) {
			if strings.Contains(query, moment) && !again {
				again = true
				create("home", "new")
			}
		}}
		require.NoError(t, removeOrphans(t.Context(), wrapped, word))
		assert.True(t, again, moment)
		version, err := vs.Newest(t.Context(), word, "home")
		require.NoError(t, err)
		require.NotNil(t, version, "the new history is deleted: %s", moment)
		_, err = client.Exec(t.Context(), "DELETE FROM words WHERE slug = 'home'")
		require.NoError(t, err)
	}

	require.NoError(t, vs.Cleanup(t.Context(), time.Now()))
	version, err := vs.Newest(t.Context(), word, "home")
	require.NoError(t, err)
	assert.Nil(t, version)
}
