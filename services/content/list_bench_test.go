package contentservice_test

import (
	"fmt"
	"testing"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
)

func benchmarkList(b *testing.B, uri string) {
	service, server := createContentService(b)
	blogs := utils.Must(service.DB().Model("blog"))
	tags := utils.Must(service.DB().Model("tag"))
	for i := range 100 {
		tagID := utils.Must(tags.Create(b.Context(), entity.New().Set("name", fmt.Sprint("tag ", i))))
		utils.Must(blogs.Create(b.Context(), entity.New().
			Set("name", fmt.Sprint("blog ", i)).
			Set("tags", entity.New().Set("id", tagID))))
	}

	handler := server.App.Handler()
	ctx := &fasthttp.RequestCtx{}
	ctx.Request.SetRequestURI(uri)
	b.ReportAllocs()
	for b.Loop() {
		ctx.Response.Reset()
		handler(ctx)
	}
	require.Equal(b, 200, ctx.Response.StatusCode(), string(ctx.Response.Body()))
}

func BenchmarkList(b *testing.B) {
	benchmarkList(b, "/content/blog?limit=100&sort=-id")
}

func BenchmarkListFilterAndRelation(b *testing.B) {
	benchmarkList(b, `/content/blog?limit=100&select=name,tags&filter={"name":{"$like":"blog%25"}}`)
}
