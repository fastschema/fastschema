package entdbadapter

import (
	"context"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/require"
)

func benchModel(b *testing.B, name string, articles int) (db.Client, db.Model) {
	b.Helper()
	client := newBlogClient(b)
	fillBlog(b, client, articles, max(articles/20, 1), max(articles/20, 2))
	b.ReportAllocs()
	return client, utils.Must(client.Model(name))
}

// BenchmarkList is what the content API does for a page of a list.
func BenchmarkList(b *testing.B) {
	client, articles := benchModel(b, "article", 2000)
	ctx := context.Background()
	filter := `{"title": {"$like": "article 1%"}, "$or": [{"id": {"$gt": 10}}, {"section.name": "section 1"}]}`
	for b.Loop() {
		predicates, err := db.CreatePredicatesFromFilterObject(client.SchemaBuilder(), articles.Schema(), filter)
		require.NoError(b, err)
		total, err := articles.Query(predicates...).Count(ctx, &db.QueryOption{})
		require.NoError(b, err)
		require.NotZero(b, total)
		records, err := articles.Query(predicates...).Order("-title").Limit(20).Offset(40).Get(ctx)
		require.NoError(b, err)
		require.Len(b, records, 20)
	}
}

func BenchmarkNestedRelations(b *testing.B) {
	_, articles := benchModel(b, "article", 2000)
	ctx := context.Background()
	for b.Loop() {
		records, err := articles.Query().Select("title", "section.name", "labels.name", "labels.articles").
			Limit(20).Get(ctx)
		require.NoError(b, err)
		require.Len(b, records, 20)
	}
}

func BenchmarkRelationsWithLimit(b *testing.B) {
	_, sections := benchModel(b, "section", 2000)
	ctx := context.Background()
	for b.Loop() {
		records, err := sections.Query().Select("name", "articles.title").Limit(20).
			WithRelationOptions(db.RelationOptions{"articles": {Limit: 5}}).Get(ctx)
		require.NoError(b, err)
		require.Len(b, records, 20)
	}
}

// BenchmarkForeignKeys reads the records that refer to a few others in large tables.
func BenchmarkForeignKeys(b *testing.B) {
	client, _ := benchModel(b, "section", 20_000)
	ctx := context.Background()
	for name, model := range map[string]db.Model{
		"one to many":  utils.Must(client.Model("section")),
		"many to many": utils.Must(client.Model("label")),
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				records, err := model.Query().Select("name", "articles.title").Limit(10).Get(ctx)
				require.NoError(b, err)
				require.Len(b, records, 10)
			}
		})
	}
	b.Run("many to many from the owner", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			records, err := utils.Must(client.Model("article")).Query().Select("title", "labels.name").Limit(10).Get(ctx)
			require.NoError(b, err)
			require.Len(b, records, 10)
		}
	})
}

func BenchmarkCreate(b *testing.B) {
	client, _ := benchModel(b, "article", 100)
	ctx := context.Background()
	for b.Loop() {
		require.NoError(b, db.WithTx(client, ctx, func(tx db.Client) error {
			_, err := utils.Must(tx.Model("article")).CreateFromJSON(ctx,
				`{"title": "new", "meta": {"views": 1}, "section": {"id": 1}, "labels": [{"id": 1}, {"id": 2}]}`)
			return err
		}))
	}
}

func BenchmarkUpdate(b *testing.B) {
	_, articles := benchModel(b, "article", 100)
	ctx := context.Background()
	for b.Loop() {
		_, err := articles.Mutation().Where(db.EQ("id", 1)).Update(ctx, entity.New().Set("title", "changed"))
		require.NoError(b, err)
	}
}

func BenchmarkPredicates(b *testing.B) {
	client, articles := benchModel(b, "article", 10)
	b.ResetTimer()
	for b.Loop() {
		_, err := createEntPredicates(client.(EntAdapter), articles.(*Model), []*db.Predicate{
			db.EQ("title", "a"), db.Or(db.GT("id", 1), db.EQ("section.name", "a"), db.EQ("labels.name", "b")),
		})
		require.NoError(b, err)
	}
}
