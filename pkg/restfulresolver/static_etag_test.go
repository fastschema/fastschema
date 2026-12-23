package restfulresolver_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Embedded files have no modification time, so a client can only find out by the
// ETag that its copy is current.
func TestStaticEmbeddedFilesNotModified(t *testing.T) {
	files := fstest.MapFS{
		"dash/index.html": {Data: []byte("<p>index</p>")},
		"dash/app.js":     {Data: []byte("let a = 1")},
	}
	resources := fs.NewResourcesManager()
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources,
		Logger:          logger.CreateMockLogger(true),
		StaticFSs: []*fs.StaticFs{{
			BasePath: "/dash", RootFS: http.FS(files), FSPrefix: "dash", NotFoundFile: "dash/index.html",
		}},
	}).Server()
	get := func(path, etag string) (int, string, string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("If-None-Match", etag)
		resp, err := server.Test(req)
		require.NoError(t, err)
		return resp.StatusCode, resp.Header.Get("ETag"), utils.Must(utils.ReadCloserToString(resp.Body))
	}

	etags := map[string]bool{}
	for path, content := range map[string]string{"/dash/app.js": "let a = 1", "/dash/deep/link": "<p>index</p>"} {
		status, etag, body := get(path, "")
		assert.Equal(t, 200, status)
		assert.Equal(t, content, body)
		require.NotEmpty(t, etag, path)
		etags[etag] = true

		status, _, body = get(path, etag)
		assert.Equal(t, 304, status, path)
		assert.Empty(t, body, path)
	}
	assert.Len(t, etags, 2, "different files need different tags")

	_, etag, _ := get("/dash/app.js", "")
	files["dash/app.js"] = &fstest.MapFile{Data: []byte("let a = 2")}
	status, newEtag, body := get("/dash/app.js", etag)
	assert.Equal(t, 200, status)
	assert.Equal(t, "let a = 2", body)
	assert.NotEqual(t, etag, newEtag)
}
