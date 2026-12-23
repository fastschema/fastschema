package restfulresolver_test

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Files that users uploaded must not run scripts on the origin of the app.
func TestStaticUntrustedFiles(t *testing.T) {
	dir := tempDir(t)
	active := map[string]string{
		"page.html":  "<script>1</script>",
		"image.svg":  `<svg xmlns="http://www.w3.org/2000/svg"></svg>`,
		"data.xml":   `<?xml version="1.0"?><a></a>`,
		"page":       "<html></html>",
		"page.html.": "<html></html>",
	}
	passive := map[string]string{"image.png": "\x89PNG\r\n\x1a\n", "notes.txt": "<html></html>", "file.pdf": "%PDF-1.4"}
	for _, files := range []map[string]string{active, passive} {
		for name, content := range files {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
		}
	}

	resources := fs.NewResourcesManager()
	require.NoError(t, resources.Init())
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources,
		Logger:          logger.CreateMockLogger(true),
		StaticFSs: []*fs.StaticFs{
			{BasePath: "/files", RootDir: dir, Config: &fs.StaticConfig{Untrusted: true, Compress: true, ByteRange: true}},
			{BasePath: "/site", RootDir: dir},
		},
	}).Server()
	get := func(path string) (header func(string) string) {
		resp, err := server.Test(httptest.NewRequest("GET", path, nil))
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, 200, resp.StatusCode, path)
		return resp.Header.Get
	}

	for name := range active {
		if entries, _ := filepath.Glob(filepath.Join(dir, name)); len(entries) == 0 {
			continue // Windows removes a dot at the end.
		}
		header := get("/files/" + name)
		assert.Equal(t, "attachment", header("Content-Disposition"), name)
		assert.Equal(t, "sandbox", header("Content-Security-Policy"), name)
		assert.Equal(t, "nosniff", header("X-Content-Type-Options"), name)
	}
	for name := range passive {
		header := get("/files/" + name)
		assert.Empty(t, header("Content-Disposition"), name)
		assert.Equal(t, "nosniff", header("X-Content-Type-Options"), name)
	}
	assert.Empty(t, get("/site/page.html")("Content-Disposition"), "files of the application are trusted")
}

// tempDir is t.TempDir, but it does not fail if the server still has open files,
// which cannot be removed on Windows.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "static")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
