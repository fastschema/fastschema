package restfulresolver_test

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/rclonefs"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Nothing of an uploaded file may be left after its deletion, even if it has
// just been served.
func TestStaticUntrustedDeleteServedFile(t *testing.T) {
	dir := t.TempDir()
	disk, err := rclonefs.NewLocal(&rclonefs.RcloneLocalConfig{Name: "public", Root: dir, PublicPath: "/files"})
	require.NoError(t, err)
	content := strings.Repeat("Some notes. ", 1000)
	_, err = disk.PutReader(t.Context(), strings.NewReader(content), uint64(len(content)), "text/plain", "notes.txt")
	require.NoError(t, err)

	resources := fs.NewResourcesManager()
	require.NoError(t, resources.Init())
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources,
		Logger:          logger.CreateMockLogger(true),
		StaticFSs: []*fs.StaticFs{{
			BasePath: "/files", RootDir: dir, Config: &fs.StaticConfig{Untrusted: true, Compress: true, ByteRange: true},
		}},
	}).Server()
	for _, encoding := range []string{"gzip", "br", "zstd", ""} {
		req := httptest.NewRequest("GET", "/files/notes.txt", nil)
		req.Header.Set("Accept-Encoding", encoding)
		resp, err := server.Test(req, -1)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, 200, resp.StatusCode)
		if encoding == "gzip" || encoding == "br" {
			assert.Equal(t, encoding, resp.Header.Get("Content-Encoding"))
		}
	}

	require.NoError(t, disk.Delete(context.Background(), "notes.txt"))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}
