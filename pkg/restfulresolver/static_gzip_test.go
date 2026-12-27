package restfulresolver_test

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/gzipfs"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Files that are stored with gzip look the same to clients as other files.
func TestStaticGzipFiles(t *testing.T) {
	content := strings.Repeat("let a = 1\n", 100)
	var stored bytes.Buffer
	writer := gzip.NewWriter(&stored)
	_, err := writer.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	newServer := func(rootFS http.FileSystem) *restfulresolver.Server {
		return restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
			ResourceManager: fs.NewResourcesManager(),
			Logger:          logger.CreateMockLogger(true),
			StaticFSs:       []*fs.StaticFs{{BasePath: "/dash", RootFS: rootFS, FSPrefix: "dash"}},
		}).Server()
	}
	plain := newServer(http.FS(fstest.MapFS{"dash/app.js": {Data: []byte(content)}}))
	server := newServer(gzipfs.New(fstest.MapFS{"dash/app.js.gz": {Data: stored.Bytes()}}).HTTP())
	get := func(server *restfulresolver.Server, headers map[string]string) (*http.Response, []byte) {
		req := httptest.NewRequest(http.MethodGet, "/dash/app.js", nil)
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		resp, err := server.Test(req)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp, body
	}

	want, _ := get(plain, nil)
	for encoding, body := range map[string][]byte{
		"": []byte(content), "gzip": stored.Bytes(), "gzip, deflate, br, zstd": stored.Bytes(),
	} {
		resp, got := get(server, map[string]string{"Accept-Encoding": encoding})
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, body, got, encoding)
		assert.Equal(t, want.Header.Get("Content-Type"), resp.Header.Get("Content-Type"))
		assert.Equal(t, want.Header.Get("ETag"), resp.Header.Get("ETag"))
		assert.Equal(t, "Accept-Encoding", resp.Header.Get("Vary"))
		if encoding == "" {
			assert.Empty(t, resp.Header.Get("Content-Encoding"))
		} else {
			assert.Equal(t, "gzip", resp.Header.Get("Content-Encoding"))
		}
	}

	// Other clients get the encoding that they support.
	resp, _ := get(server, map[string]string{"Accept-Encoding": "br"})
	assert.Equal(t, "br", resp.Header.Get("Content-Encoding"))

	for _, encoding := range []string{"", "gzip"} {
		resp, body := get(server, map[string]string{
			"Accept-Encoding": encoding, "If-None-Match": want.Header.Get("ETag"),
		})
		assert.Equal(t, http.StatusNotModified, resp.StatusCode)
		assert.Empty(t, body)
		assert.Empty(t, resp.Header.Get("Content-Encoding"))
	}
}
