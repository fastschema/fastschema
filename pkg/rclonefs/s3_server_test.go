package rclonefs

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPrivateS3Server needs an S3 server that checks signatures. FS_TEST_S3 is its address
// with the keys, such as http://key:secret@localhost:9000.
func TestPrivateS3Server(t *testing.T) {
	address := os.Getenv("FS_TEST_S3")
	if address == "" {
		t.Skip("FS_TEST_S3 is not set")
	}
	server, err := url.Parse(address)
	require.NoError(t, err)
	secret, _ := server.User.Password()
	disks, err := NewFromConfig([]*fs.DiskConfig{{
		Name: "documents", Driver: "s3", Root: "/files", Provider: "Other", Bucket: "fs-test-private",
		Endpoint: server.Scheme + "://" + server.Host, Region: "us-east-1", ForcePathStyle: true,
		AccessKeyID: server.User.Username(), SecretAccessKey: secret, Private: true,
	}}, t.TempDir())
	require.NoError(t, err)
	disk := disks[0]

	const name = "2026/01/h\u00f3a \u0111\u01a1n #1 100%.txt"
	_, err = disk.PutReader(t.Context(), strings.NewReader("0123456789"), 10, "text/plain", name)
	require.NoError(t, err)
	get := func(address, byteRange string) (int, http.Header, string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
		require.NoError(t, err)
		if byteRange != "" {
			req.Header.Set("Range", byteRange)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, resp.Header, string(body)
	}

	header := fs.FileHeader{
		ContentType: "application/octet-stream", ContentDisposition: "attachment; filename*=utf-8''h%C3%B3a",
		CacheControl: "private, max-age=30",
	}
	link, err := disk.(fs.FileURLSigner).SignFileURL(t.Context(), name, header, 2*time.Second)
	require.NoError(t, err)
	status, headers, body := get(link, "")
	assert.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "0123456789", body)
	assert.Equal(t, header.ContentType, headers.Get("Content-Type"))
	assert.Equal(t, header.ContentDisposition, headers.Get("Content-Disposition"))
	assert.Equal(t, header.CacheControl, headers.Get("Cache-Control"))
	status, _, body = get(link, "bytes=2-4")
	assert.Equal(t, http.StatusPartialContent, status)
	assert.Equal(t, "234", body)

	// Neither the path nor a changed link opens the file, and the link expires.
	plain, _, _ := strings.Cut(link, "?")
	for _, changed := range []string{
		plain, strings.Replace(link, "X-Amz-Expires=2", "X-Amz-Expires=9999", 1),
		strings.Replace(link, "attachment", "inline", 1),
	} {
		status, _, _ = get(changed, "")
		assert.Equal(t, http.StatusForbidden, status, changed)
	}
	time.Sleep(3 * time.Second)
	status, _, _ = get(link, "")
	assert.Equal(t, http.StatusForbidden, status)

	content, err := disk.(fs.FileOpener).OpenFile(t.Context(), name)
	require.NoError(t, err)
	assert.Equal(t, "789", readPart(t, content, 7, 3))
	require.NoError(t, disk.Delete(t.Context(), name))
	_, err = disk.(fs.FileOpener).OpenFile(t.Context(), name)
	require.ErrorIs(t, err, os.ErrNotExist)
}
