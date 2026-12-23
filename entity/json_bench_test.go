package entity_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/fastschema/fastschema/entity"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// articleList is a page of a list with relations of relations.
func articleList() []*entity.Entity {
	id := uuid.MustParse("01a2a382-82be-7d3a-9150-aa6732be758f")
	record := func(depth int) *entity.Entity {
		return entity.New(id).
			Set("title", "An <b>article</b> \"with\" quotes").
			Set("views", uint64(12)).
			Set("score", 1.5).
			Set("depth", depth).
			Set("published", true).
			Set("meta", map[string]any{"tags": []any{"a", "b"}}).
			Set("created_at", time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC))
	}

	list := make([]*entity.Entity, 20)
	for i := range list {
		labels := make([]*entity.Entity, 5)
		for j := range labels {
			labels[j] = record(1).Set("articles", []*entity.Entity{record(2), record(2)})
		}
		list[i] = record(0).Set("section", record(1).Set("parent", record(2))).Set("labels", labels)
	}
	return list
}

func BenchmarkMarshalJSON(b *testing.B) {
	list := articleList()
	b.ReportAllocs()
	for b.Loop() {
		_, err := json.Marshal(list)
		require.NoError(b, err)
	}
}

func BenchmarkUnmarshalJSON(b *testing.B) {
	data, err := json.Marshal(articleList()[0])
	require.NoError(b, err)
	b.ReportAllocs()
	for b.Loop() {
		_, err := entity.NewEntityFromJSON(string(data))
		require.NoError(b, err)
	}
}
