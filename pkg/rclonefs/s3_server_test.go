package rclonefs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	rclonefs "github.com/rclone/rclone/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestS3Server runs against a real server. S3_TEST_CONFIG has the settings of the disk, for
// example:
//
//	{"provider": "Minio", "endpoint": "http://127.0.0.1:9000", "access_key_id": "...", "secret_access_key": "..."}
//
// The test creates a bucket if there is none in the settings.
func TestS3Server(t *testing.T) {
	settings := os.Getenv("S3_TEST_CONFIG")
	if settings == "" {
		t.Skip("S3_TEST_CONFIG is not set")
	}

	bucket := fmt.Sprintf("test-%d", time.Now().UnixNano())
	config := func() *RcloneS3Config {
		config := &RcloneS3Config{Name: "s3", Root: "some/root", Bucket: bucket}
		require.NoError(t, json.Unmarshal([]byte(settings), config))
		return config
	}
	disk, err := NewS3(config())
	require.NoError(t, err)

	ctx := context.Background()
	for name, size := range map[string]int{"small.png": 10, "ünï cödé & +.txt": 20, "empty.txt": 0, "large.bin": 12 << 20} {
		t.Run(name, func(t *testing.T) {
			content := bytes.Repeat([]byte("x"), size)
			file, err := disk.PutReader(ctx, bytes.NewReader(content), uint64(size), "ignored/type", "2026/"+name)
			require.NoError(t, err)
			assert.Equal(t, uint64(size), file.Size)
			assert.Equal(t, "2026/"+name, file.Path)

			object, err := disk.(*RcloneS3).NewObject(ctx, "2026/"+name)
			require.NoError(t, err)
			assert.Equal(t, int64(size), object.Size())
			reader, err := object.Open(ctx)
			require.NoError(t, err)
			stored, err := io.ReadAll(reader)
			require.NoError(t, err)
			assert.NoError(t, reader.Close())
			assert.True(t, bytes.Equal(content, stored))
			t.Logf("type=%s modified=%s", rclonefs.MimeType(ctx, object), object.ModTime(ctx).Format(time.RFC3339))

			require.NoError(t, disk.Delete(ctx, "2026/"+name))
			assert.Error(t, disk.Delete(ctx, "2026/"+name))
		})
	}

	// A reader that ends early must not leave a broken file.
	_, err = disk.PutReader(ctx, strings.NewReader("short"), 100, "", "short.txt")
	assert.Error(t, err)
	_, err = disk.(*RcloneS3).NewObject(ctx, "short.txt")
	assert.Error(t, err)

	wrong := config()
	wrong.SecretAccessKey = "wrong"
	disk, err = NewS3(wrong)
	require.NoError(t, err)
	_, err = disk.PutReader(ctx, strings.NewReader("a"), 1, "", "a.txt")
	assert.Error(t, err)
}
