package entdbadapter

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newBlogClient has articles, which have a section (o2m) and labels (m2m).
func newBlogClient(tb testing.TB) db.Client {
	tb.Helper()
	const id = `{"type": "uint64", "name": "id", "label": "ID", "db": {"key": "PRI", "increment": true}}`
	dir := tb.TempDir()
	for name, content := range map[string]string{
		"article": `{"name": "article", "namespace": "articles", "label_field": "title", "fields": [` + id + `,
			{"type": "string", "name": "title", "label": "Title", "sortable": true},
			{"type": "text", "name": "body", "label": "Body", "optional": true},
			{"type": "json", "name": "meta", "label": "Meta", "optional": true},
			{"type": "relation", "name": "section", "label": "Section", "optional": true,
				"relation": {"schema": "section", "field": "articles", "type": "o2m"}},
			{"type": "relation", "name": "labels", "label": "Labels", "optional": true,
				"relation": {"schema": "label", "field": "articles", "type": "m2m", "owner": true}}]}`,
		"section": `{"name": "section", "namespace": "sections", "label_field": "name", "fields": [` + id + `,
			{"type": "string", "name": "name", "label": "Name", "sortable": true},
			{"type": "relation", "name": "articles", "label": "Articles", "optional": true,
				"relation": {"schema": "article", "field": "section", "type": "o2m", "owner": true}}]}`,
		"label": `{"name": "label", "namespace": "labels", "label_field": "name", "fields": [` + id + `,
			{"type": "string", "name": "name", "label": "Name", "sortable": true},
			{"type": "relation", "name": "articles", "label": "Articles", "optional": true,
				"relation": {"schema": "article", "field": "labels", "type": "m2m"}}]}`,
	} {
		require.NoError(tb, os.WriteFile(filepath.Join(dir, name+".json"), []byte(content), 0o600))
	}
	client, err := NewTestClient(tb.TempDir(), utils.Must(schema.NewBuilderFromDir(dir)))
	require.NoError(tb, err)
	tb.Cleanup(func() { _ = client.Close() })
	return client
}

// fillBlog creates articles with a section and two of the labels.
func fillBlog(tb testing.TB, client db.Client, articles, sections, labels int) {
	tb.Helper()
	numbers := `WITH RECURSIVE numbers(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM numbers WHERE n < ?) `
	for _, insert := range []struct {
		query string
		args  []any
	}{
		{numbers + `INSERT INTO sections (id, name) SELECT n, 'section ' || n FROM numbers`, []any{sections}},
		{numbers + `INSERT INTO labels (id, name) SELECT n, 'label ' || n FROM numbers`, []any{labels}},
		{numbers + `INSERT INTO articles (id, title, body, meta, section_id)
			SELECT n, 'article ' || n, 'a text that is a bit longer', '{"views":12,"tags":["a","b"]}', n % ? + 1 FROM numbers`,
			[]any{articles, sections}},
		{numbers + `INSERT INTO articles_labels (labels, articles) SELECT n % ? + 1, n FROM numbers`, []any{articles, labels}},
		{numbers + `INSERT INTO articles_labels (labels, articles) SELECT (n + 1) % ? + 1, n FROM numbers`, []any{articles, labels}},
	} {
		_, err := client.Exec(context.Background(), insert.query, insert.args...)
		require.NoError(tb, err)
	}
}

// The databases limit the arguments of a query.
func TestRelationsOfManyRecords(t *testing.T) {
	client := newBlogClient(t)
	fillBlog(t, client, 33_000, 10, 10)
	articles := utils.Must(client.Model("article"))

	for _, options := range []db.RelationOptions{nil, {"labels": {Limit: 1}}} {
		entities, err := articles.Query().Select("title", "section.name", "labels.name").
			WithRelationOptions(options).Get(context.Background())
		require.NoError(t, err)
		require.Len(t, entities, 33_000)
		for _, e := range entities {
			section, ok := e.Get("section").(*entity.Entity)
			require.True(t, ok)
			require.NotEmpty(t, section.GetString("name"))
			require.Len(t, e.Get("labels"), utils.If(options == nil, 2, 1))
		}
	}
	assert.Zero(t, client.DB().Stats().InUse)
}
