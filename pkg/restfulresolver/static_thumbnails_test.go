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

// The app sends thumbnails after it has checked the file. The copies on a public disk must
// not be a way around that, whatever spelling the file system accepts.
func TestStaticUntrustedThumbnails(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		".thumbnails/ab/a.jpg": "secret copy", "2026/.thumbnails/a.jpg": "public", ".thumbnails2/a.jpg": "public", "a.jpg": "public",
	} {
		name = filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(name), 0o755))
		require.NoError(t, os.WriteFile(name, []byte(content), 0o600))
	}
	for _, base := range []string{"/files", "/files/", "/"} {
		server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
			ResourceManager: fs.NewResourcesManager(),
			Logger:          logger.CreateMockLogger(true),
			StaticFSs: []*fs.StaticFs{
				{BasePath: base, RootDir: dir, Config: &fs.StaticConfig{Untrusted: true, ByteRange: true}},
			},
		}).Server()
		prefix := "/files/"
		if base == "/" {
			prefix = "/"
		}
		get := func(address string) (int, string) {
			resp, err := server.Test(httptest.NewRequest("GET", address, nil))
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			body := make([]byte, 100)
			n, _ := resp.Body.Read(body)
			return resp.StatusCode, string(body[:n])
		}
		for _, name := range []string{
			".thumbnails/ab/a.jpg", ".THUMBNAILS/ab/a.jpg", "%2ethumbnails/ab/a.jpg", "%2Ethumbnail%73/ab/a.jpg",
			"/.thumbnails/ab/a.jpg", "./.thumbnails/ab/a.jpg", "a/../.thumbnails/ab/a.jpg", ".thumbnails%2fab/a.jpg",
			".thumbnails%5cab/a.jpg", "%5c.thumbnails%5cab%5ca.jpg", ".%5c.thumbnails/ab/a.jpg", ".thumbnails./ab/a.jpg",
			".thumbnails%20/ab/a.jpg", ".%20/.thumbnails/ab/a.jpg", ".../.thumbnails/ab/a.jpg", "THUMBN~1/ab/a.jpg",
			".thumbnails::$INDEX_ALLOCATION/ab/a.jpg", ".thumbnails:$I30:$INDEX_ALLOCATION/ab/a.jpg", ".thumbnail%C5%BF/ab/a.jpg",
			"../abcde/.thumbnails/ab/a.jpg",
		} {
			_, body := get(prefix + name)
			assert.NotContains(t, body, "secret", base+" "+name)
		}
		status, _ := get(prefix + ".thumbnails/ab/a.jpg")
		assert.Equal(t, 404, status)
		for _, name := range []string{"a.jpg", "2026/.thumbnails/a.jpg", ".thumbnails2/a.jpg", "%61.jpg"} {
			status, body := get(prefix + name)
			assert.Equal(t, 200, status, base+" "+name)
			assert.Equal(t, "public", body)
		}
	}
}
