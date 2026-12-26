package rclonefs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	rclonefs "github.com/rclone/rclone/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewS3(t *testing.T) {
	config := &RcloneS3Config{
		Name:            "s3",
		Root:            "/path/to/root",
		Provider:        "Minio",
		Region:          "us-east-2",
		ChunkSize:       1024 * 1024,
		AccessKeyID:     "access_key_id",
		SecretAccessKey: "secret_access_key",
		BaseURL:         "base_url",
		ACL:             "acl",
	}

	disk, err := NewS3(config)
	assert.NoError(t, err)
	assert.NotNil(t, disk)

	rs3, ok := disk.(*RcloneS3)
	assert.True(t, ok)
	assert.Equal(t, config.Name, rs3.Disk)
	assert.Equal(t, config.Root, rs3.Root())
	assert.Equal(t, config.Provider, rs3.config.Provider)
	assert.Equal(t, config.Region, rs3.config.Region)
	assert.Equal(t, config.Endpoint, rs3.config.Endpoint)
	assert.Equal(t, config.ChunkSize, rs3.config.ChunkSize)
	assert.Equal(t, config.AccessKeyID, rs3.config.AccessKeyID)
	assert.Equal(t, config.SecretAccessKey, rs3.config.SecretAccessKey)
	assert.Equal(t, config.BaseURL, rs3.config.BaseURL)
	assert.Equal(t, config.ACL, rs3.config.ACL)
}

func TestRcloneS3URL(t *testing.T) {
	cfg := &RcloneS3Config{
		Name:            "s3",
		Root:            "/path/to/root",
		Provider:        "DigitalOcean",
		Region:          "region",
		Endpoint:        "endpoint",
		ChunkSize:       1024 * 1024,
		AccessKeyID:     "access_key_id",
		SecretAccessKey: "secret_access_key",
		BaseURL:         "http://base_url",
		ACL:             "acl",
	}

	disk, err := NewS3(cfg)
	assert.NoError(t, err)
	assert.NotNil(t, disk)

	rs3, ok := disk.(*RcloneS3)
	assert.True(t, ok)

	filepath := "/path/to/file.txt"
	expectedURL := "http://base_url/path/to/root/path/to/file.txt"
	actualURL := rs3.URL(filepath)
	assert.Equal(t, expectedURL, actualURL)
}

func TestS3SignsContent(t *testing.T) {
	assert.True(t, signsContent(&RcloneS3Config{Provider: "AWS", Endpoint: "http://localhost:4566"}))
	assert.False(t, signsContent(&RcloneS3Config{Provider: "AWS", Endpoint: "https://s3.example.com"}))
	assert.False(t, signsContent(&RcloneS3Config{Provider: "AWS"}))
	assert.False(t, signsContent(&RcloneS3Config{Provider: "Minio", Endpoint: "http://localhost:9000"}))
}

func TestS3UploadParts(t *testing.T) {
	const mebi = 1 << 20
	var mu sync.Mutex
	var requests []string
	stored := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		size, _ := io.Copy(io.Discard, r.Body)
		query := r.URL.Query()
		w.Header().Set("ETag", `"etag"`)
		switch {
		case r.URL.Path == "/bucket":
		case query.Has("uploads"):
			_, _ = io.WriteString(w, "<InitiateMultipartUploadResult><UploadId>id</UploadId></InitiateMultipartUploadResult>")
		case r.Method == http.MethodPost:
			_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><ETag>"etag"</ETag></CompleteMultipartUploadResult>`)
		case r.Method == http.MethodPut:
			stored += int(size)
			requests = append(requests, fmt.Sprintf("%s:%d", query.Get("partNumber"), size))
		case r.Method == http.MethodHead:
			w.Header().Set("Content-Length", strconv.Itoa(stored))
		}
	}))
	defer server.Close()

	for _, test := range []struct {
		name      string
		size      int
		chunkSize rclonefs.SizeSuffix
		expected  []string
	}{
		{"empty file", 0, 0, []string{":0"}},
		{"one byte", 1, 0, []string{"1:1"}},
		{"one part", 5 * mebi, 0, []string{"1:5242880"}},
		{"default chunk size", 11 * mebi, 0, []string{"1:5242880", "2:5242880", "3:1048576"}},
		{"larger chunk size", 11 * mebi, 8 * mebi, []string{"1:8388608", "2:3145728"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			requests, stored = nil, 0
			disk, err := NewS3(&RcloneS3Config{
				Name: "s3", Provider: "Other", Bucket: "bucket", Endpoint: server.URL, ForcePathStyle: true,
				ChunkSize: test.chunkSize, AccessKeyID: "key", SecretAccessKey: "secret",
			})
			require.NoError(t, err)

			// Like the body of a request, the reader cannot seek.
			reader := io.MultiReader(bytes.NewReader(make([]byte, test.size)))
			file, err := disk.PutReader(context.Background(), reader, uint64(test.size), "", "file.bin")
			require.NoError(t, err)
			assert.Equal(t, uint64(test.size), file.Size)
			assert.Equal(t, test.expected, requests)
		})
	}
}
