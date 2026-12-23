package restfulresolver_test

import (
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
)

func benchmarkRequest(b *testing.B, method, uri, body string) {
	resources := fs.NewResourcesManager()
	resources.Middlewares = append(resources.Middlewares, func(c fs.Context) error { return c.Next() })
	resources.Add(fs.Get("content/:schema/:id", func(c fs.Context, _ any) (string, error) {
		return c.Arg("schema") + c.Arg("select"), nil
	}))
	resources.Add(fs.Post("content/:schema", func(c fs.Context, _ any) (string, error) {
		payload, err := c.Payload()
		if err != nil {
			return "", err
		}
		return payload.GetString("name"), nil
	}))
	handler := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources, Logger: logger.CreateMockLogger(true),
	}).Server().App.Handler()

	ctx := &fasthttp.RequestCtx{}
	ctx.Request.Header.SetMethod(method)
	ctx.Request.SetRequestURI(uri)
	ctx.Request.Header.SetCookie("UUID", "0190a8a0-0000-7000-8000-000000000000")
	ctx.Request.SetBodyString(body)
	b.ReportAllocs()
	for b.Loop() {
		ctx.Response.Reset()
		handler(ctx)
	}
	require.Equal(b, 200, ctx.Response.StatusCode(), string(ctx.Response.Body()))
}

func BenchmarkRequestGet(b *testing.B) {
	benchmarkRequest(b, "GET", "/content/blog/1?select=id,name&sort=-id&limit=10", "")
}

func BenchmarkRequestPost(b *testing.B) {
	benchmarkRequest(b, "POST", "/content/blog", `{"name": "blog", "tags": [{"id": 1}, {"id": 2}], "meta": {"a": [1, 2, 3]}}`)
}
