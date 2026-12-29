package rclonefs

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const thumbnailDir = fs.ThumbnailsDir + "/ab/cdef"

func TestLocalThumbnails(t *testing.T) {
	disk, err := NewLocal(&RcloneLocalConfig{Name: "files", Root: t.TempDir()})
	require.NoError(t, err)
	thumbnails, ok := disk.(fs.ThumbnailDisk)
	require.True(t, ok)
	require.NoError(t, thumbnails.DeleteThumbnails(t.Context(), thumbnailDir), "there is no directory")

	var writers sync.WaitGroup
	for range 10 {
		writers.Go(func() {
			assert.NoError(t, thumbnails.PutThumbnail(t.Context(), thumbnailDir+"/a.jpg", []byte("0123456789")))
			content, err := thumbnails.OpenFile(t.Context(), thumbnailDir+"/a.jpg")
			if assert.NoError(t, err) {
				assert.Equal(t, "0123456789", readPart(t, content, 0, content.Size))
			}
		})
	}
	writers.Wait()
	require.NoError(t, thumbnails.PutThumbnail(t.Context(), thumbnailDir+"/b.png", []byte("b")))
	entries, err := os.ReadDir(filepath.Join(disk.Root(), thumbnailDir))
	require.NoError(t, err)
	assert.Len(t, entries, 2, "no temporary files are left")

	require.NoError(t, thumbnails.DeleteThumbnails(t.Context(), thumbnailDir))
	_, err = os.Stat(filepath.Join(disk.Root(), thumbnailDir))
	require.ErrorIs(t, err, os.ErrNotExist)
	require.Error(t, thumbnails.PutThumbnail(t.Context(), "../a.jpg", []byte("x")))
}

func TestLocalThumbnailThatIsOpen(t *testing.T) {
	disk, err := NewLocal(&RcloneLocalConfig{Name: "files", Root: t.TempDir()})
	require.NoError(t, err)
	thumbnails := disk.(fs.ThumbnailDisk)
	require.NoError(t, thumbnails.PutThumbnail(t.Context(), thumbnailDir+"/a.jpg", []byte("same")))
	file, err := os.Open(filepath.Join(disk.Root(), thumbnailDir, "a.jpg"))
	require.NoError(t, err)
	defer func() { _ = file.Close() }()
	require.NoError(t, thumbnails.PutThumbnail(t.Context(), thumbnailDir+"/a.jpg", []byte("same")))
	entries, err := os.ReadDir(filepath.Join(disk.Root(), thumbnailDir))
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

func TestS3Thumbnails(t *testing.T) {
	var mu sync.Mutex
	objects := map[string]string{"/bucket/files/other.jpg": "original"}
	types := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		query := r.URL.Query()
		w.Header().Set("ETag", `"etag"`)
		switch {
		case r.Method == http.MethodPut && r.URL.Path != "/bucket":
			objects[r.URL.Path] = string(body)
			types[r.URL.Path] += r.Header.Get("Content-Type")
		case r.Method == http.MethodPost && query.Has("uploads"):
			types[r.URL.Path] += r.Header.Get("Content-Type")
			_, _ = io.WriteString(w, "<InitiateMultipartUploadResult><UploadId>id</UploadId></InitiateMultipartUploadResult>")
		case r.Method == http.MethodPost:
			_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><ETag>"etag"</ETag></CompleteMultipartUploadResult>`)
		case r.Method == http.MethodDelete:
			delete(objects, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && query.Has("prefix"):
			result := "<ListBucketResult>"
			for name := range objects {
				key := strings.TrimPrefix(name, "/bucket/")
				if strings.HasPrefix(key, query.Get("prefix")) {
					result += "<Contents><Key>" + key + "</Key><Size>1</Size><LastModified>2026-01-01T00:00:00Z</LastModified></Contents>"
				}
			}
			_, _ = io.WriteString(w, result+"</ListBucketResult>")
		}
	}))
	defer server.Close()

	disk, err := NewS3(&RcloneS3Config{
		Name: "store", Root: "files", Provider: "Other", Bucket: "bucket", Endpoint: server.URL, ForcePathStyle: true,
		AccessKeyID: "key", SecretAccessKey: "secret",
	})
	require.NoError(t, err)
	thumbnails, ok := disk.(fs.ThumbnailDisk)
	require.True(t, ok)
	require.NoError(t, thumbnails.DeleteThumbnails(t.Context(), thumbnailDir), "there are no files")
	require.NoError(t, thumbnails.PutThumbnail(t.Context(), thumbnailDir+"/a.jpg", []byte("a")))
	require.NoError(t, thumbnails.PutThumbnail(t.Context(), thumbnailDir+"/b.png", []byte("b")))
	assert.Len(t, objects, 3)
	assert.Contains(t, types["/bucket/files/"+thumbnailDir+"/a.jpg"], "image/jpeg")
	assert.Contains(t, types["/bucket/files/"+thumbnailDir+"/b.png"], "image/png")
	require.NoError(t, thumbnails.DeleteThumbnails(t.Context(), thumbnailDir))
	assert.Equal(t, map[string]string{"/bucket/files/other.jpg": "original"}, objects)
}
