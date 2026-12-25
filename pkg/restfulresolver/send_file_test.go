package restfulresolver_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
)

func TestSendFile(t *testing.T) {
	dir := tempDir(t)
	file := filepath.Join(dir, "a b%20#1.txt")
	require.NoError(t, os.WriteFile(file, []byte("0123456789"), 0o600))
	workDir, err := os.Getwd()
	require.NoError(t, err)

	resources := fs.NewResourcesManager()
	paths := map[string]string{"file": file, "missing": file + "x", "dir": dir + "/", "relative": "send_file_test.go"}
	for name, path := range paths {
		resources.Add(fs.Get(name, func(fs.Context, any) (*fs.HTTPResponse, error) {
			return &fs.HTTPResponse{File: path}, nil
		}))
	}
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources, Logger: logger.CreateMockLogger(true),
	}).Server()
	get := func(name string, header http.Header) (*http.Response, string) {
		req := httptest.NewRequest(http.MethodGet, "/"+name+"?a=1", nil)
		for key := range header {
			req.Header.Set(key, header.Get(key))
		}
		resp, err := server.Test(req, -1)
		require.NoError(t, err)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp, string(body)
	}

	resp, body := get("file", http.Header{"Accept-Encoding": {"gzip"}})
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "0123456789", body)
	assert.Contains(t, resp.Header.Get("Content-Type"), "text/plain")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no compressed copy is written next to the file")

	resp, body = get("file", http.Header{"Range": {"bytes=2-4"}})
	assert.Equal(t, http.StatusPartialContent, resp.StatusCode)
	assert.Equal(t, "234", body)

	resp, body = get("missing", nil)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	assert.NotContains(t, body, filepath.Base(dir))

	resp, body = get("dir", nil)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	assert.NotContains(t, body, "a b")

	resp, body = get("relative", nil)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, body, "TestSendFile")
	assert.NotContains(t, body, workDir)
}
