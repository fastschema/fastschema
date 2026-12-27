package rclonefs

import (
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrivateDiskConfig(t *testing.T) {
	s3 := fs.DiskConfig{
		Name: "s3", Driver: "s3", Provider: "Other", Bucket: "bucket", Endpoint: "http://localhost:1", Private: true,
	}
	withS3 := func(change func(*fs.DiskConfig)) []*fs.DiskConfig {
		config := s3
		change(&config)
		return []*fs.DiskConfig{&config}
	}
	local := &fs.DiskConfig{Name: "documents", Driver: "local", Root: "documents", Private: true}

	for name, tt := range map[string]struct {
		configs []*fs.DiskConfig
		message string
	}{
		"local":            {[]*fs.DiskConfig{local}, ""},
		"s3":               {withS3(func(*fs.DiskConfig) {}), ""},
		"private acl":      {withS3(func(c *fs.DiskConfig) { c.ACL, c.BucketACL = "private", "private" }), ""},
		"owner acl":        {withS3(func(c *fs.DiskConfig) { c.ACL = "bucket-owner-full-control" }), ""},
		"public acl":       {withS3(func(c *fs.DiskConfig) { c.ACL = "public-read" }), `acl "public-read"`},
		"write acl":        {withS3(func(c *fs.DiskConfig) { c.ACL = "public-read-write" }), `acl "public-read-write"`},
		"all accounts":     {withS3(func(c *fs.DiskConfig) { c.ACL = "authenticated-read" }), `acl "authenticated-read"`},
		"public bucket":    {withS3(func(c *fs.DiskConfig) { c.BucketACL = "public-read" }), `bucket_acl "public-read"`},
		"public path":      {[]*fs.DiskConfig{{Name: "a", Driver: "local", Root: "a", Private: true, PublicPath: "/files"}}, "public_path"},
		"public path root": {[]*fs.DiskConfig{{Name: "a", Driver: "local", Root: "a", Private: true, PublicPath: "/"}}, "public_path"},
		"no name":          {[]*fs.DiskConfig{{Driver: "local", Root: "a", Private: true}}, "no name"},
		"same name": {[]*fs.DiskConfig{
			{Name: "documents", Driver: "local", Root: "a", PublicPath: "/files"}, local,
		}, "used twice"},
		"next to a public disk": {[]*fs.DiskConfig{
			{Name: "public", Driver: "local", Root: "public", PublicPath: "/files"}, local,
		}, ""},
		"inside of a public disk": {[]*fs.DiskConfig{
			{Name: "public", Driver: "local", Root: "public", PublicPath: "/files"},
			{Name: "documents", Driver: "local", Root: "public/a/b", Private: true},
		}, "in the directory of the disk [public]"},
		"same directory": {[]*fs.DiskConfig{
			{Name: "documents", Driver: "local", Root: "public/../public", Private: true},
			{Name: "public", Driver: "local", Root: "public", PublicPath: "/files"},
		}, "in the directory of the disk [public]"},
		"inside of a disk that is not served": {[]*fs.DiskConfig{
			{Name: "backup", Driver: "local", Root: "backup"},
			{Name: "documents", Driver: "local", Root: "backup/documents", Private: true},
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			disks, err := NewFromConfig(tt.configs, t.TempDir())
			if tt.message != "" {
				require.ErrorContains(t, err, tt.message)
				return
			}
			require.NoError(t, err)
			disk := disks[len(disks)-1]
			assert.True(t, fs.IsPrivateDisk(disk))
			assert.Empty(t, disk.URL("2026/01/notes.txt"))
			assert.Empty(t, disk.LocalPublicPath())
		})
	}
	assert.False(t, fs.IsPrivateDisk(nil))
}

// link makes a directory that leads to another one. Junctions need no permission.
func link(t *testing.T, target, name string) {
	t.Helper()
	if os.Symlink(target, name) != nil {
		require.NoError(t, exec.Command("cmd", "/c", "mklink", "/J", filepath.Clean(name), filepath.Clean(target)).Run())
	}
}

func TestPrivateDiskInsideOfPublicDiskByLink(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "public", "documents"), 0755))
	link(t, filepath.Join(dir, "public", "documents"), filepath.Join(dir, "linked"))
	_, err := NewFromConfig([]*fs.DiskConfig{
		{Name: "public", Driver: "local", Root: "public", PublicPath: "/files"},
		{Name: "documents", Driver: "local", Root: "linked", Private: true},
	}, dir)
	require.ErrorContains(t, err, "in the directory of the disk [public]")
}

func readPart(t *testing.T, content *fs.FileContent, offset, length int64) string {
	t.Helper()
	reader, err := content.Open(t.Context(), offset, length)
	require.NoError(t, err)
	defer func() { require.NoError(t, reader.Close()) }()
	data, err := io.ReadAll(reader)
	require.NoError(t, err)
	return string(data)
}

func TestLocalOpenFile(t *testing.T) {
	dir := t.TempDir()
	disk, err := NewLocal(&RcloneLocalConfig{Name: "documents", Root: filepath.Join(dir, "documents"), Private: true})
	require.NoError(t, err)
	opener, ok := disk.(fs.FileOpener)
	require.True(t, ok)
	const name = "2026/a b%20#\u00f3.txt"
	_, err = disk.PutReader(t.Context(), strings.NewReader("0123456789"), 10, "", name)
	require.NoError(t, err)
	content, err := opener.OpenFile(t.Context(), name)
	require.NoError(t, err)
	assert.Equal(t, int64(10), content.Size)
	assert.WithinDuration(t, time.Now(), content.ModTime, time.Minute)
	assert.Equal(t, "0123456789", readPart(t, content, 0, 10))
	assert.Equal(t, "345", readPart(t, content, 3, 3))

	// A file that is being sent can be deleted.
	reader, err := content.Open(t.Context(), 0, 10)
	require.NoError(t, err)
	require.NoError(t, disk.Delete(t.Context(), name))
	require.NoError(t, reader.Close())
	_, err = opener.OpenFile(t.Context(), name)
	require.ErrorIs(t, err, iofs.ErrNotExist)
	_, err = content.Open(t.Context(), 0, 10)
	require.ErrorIs(t, err, iofs.ErrNotExist)

	require.NoError(t, os.MkdirAll(filepath.Join(dir, "other"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "other", "secret.txt"), []byte("secret"), 0600))
	link(t, filepath.Join(dir, "other"), filepath.Join(dir, "documents", "linked"))
	for _, name := range []string{
		"", ".", "..", "2026", "missing.txt", "../other/secret.txt", "2026/../../other/secret.txt", `..\other\secret.txt`,
		"linked/secret.txt", filepath.Join(dir, "other", "secret.txt"), "a\x00b",
	} {
		_, err = opener.OpenFile(t.Context(), name)
		require.ErrorIs(t, err, iofs.ErrNotExist, name)
	}
}

// s3Store counts the requests to a store with one file.
type s3Store struct {
	mu       sync.Mutex
	requests []string
	acls     []string
	fail     bool
}

func (s *s3Store) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = io.Copy(io.Discard, r.Body)
	s.requests = append(s.requests, r.Method+" "+r.URL.Path+" "+r.Header.Get("Range"))
	if acl := r.Header.Get("X-Amz-Acl"); acl != "" {
		s.acls = append(s.acls, acl)
	}
	switch {
	case s.fail:
		w.WriteHeader(http.StatusForbidden)
	case r.Method == http.MethodPut:
		w.Header().Set("ETag", `"etag"`)
	case r.URL.Path == "/bucket/root/notes.txt":
		http.ServeContent(w, r, "", time.Unix(1_800_000_000, 0), strings.NewReader("0123456789"))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *s3Store) take() (requests []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	requests, s.requests = s.requests, nil
	return requests
}

func newS3Store(t *testing.T, proxy bool) (fs.Disk, *s3Store) {
	t.Helper()
	store := &s3Store{}
	server := httptest.NewServer(store)
	t.Cleanup(server.Close)
	disk, err := NewS3(&RcloneS3Config{
		Name: "s3", Root: "root/", Provider: "Other", Bucket: "bucket", Endpoint: server.URL, ForcePathStyle: true,
		AccessKeyID: "key", SecretAccessKey: "secret", Private: true, Proxy: proxy,
	})
	require.NoError(t, err)
	store.take()
	return disk, store
}

func TestS3SignFileURL(t *testing.T) {
	disk, store := newS3Store(t, false)
	signer, ok := disk.(fs.FileURLSigner)
	require.True(t, ok)
	header := fs.FileHeader{
		ContentType: "text/plain", ContentDisposition: `inline; filename="a b.txt"`, CacheControl: "private, max-age=5",
	}
	address, err := signer.SignFileURL(t.Context(), "notes.txt", header, time.Minute)
	require.NoError(t, err)
	assert.Equal(t, []string{"HEAD /bucket/root/notes.txt "}, store.take())
	parsed, err := url.Parse(address)
	require.NoError(t, err)
	query := parsed.Query()
	assert.Equal(t, "/bucket/root/notes.txt", parsed.Path)
	assert.Equal(t, "60", query.Get("X-Amz-Expires"))
	assert.NotEmpty(t, query.Get("X-Amz-Signature"))
	assert.Equal(t, header.ContentType, query.Get("response-content-type"))
	assert.Equal(t, header.ContentDisposition, query.Get("response-content-disposition"))
	assert.Equal(t, header.CacheControl, query.Get("response-cache-control"))
	assert.NotContains(t, address, "secret")

	for _, name := range []string{"missing.txt", "../other/notes.txt", "a/../../notes.txt", "", "."} {
		_, err = signer.SignFileURL(t.Context(), name, header, time.Minute)
		require.ErrorIs(t, err, iofs.ErrNotExist, name)
	}
	assert.Equal(t, []string{"HEAD /bucket/root/missing.txt "}, store.take(), "other paths never reach the store")
}

func TestS3Proxy(t *testing.T) {
	disk, store := newS3Store(t, true)
	_, err := disk.(fs.FileURLSigner).SignFileURL(t.Context(), "notes.txt", fs.FileHeader{}, time.Minute)
	require.ErrorIs(t, err, errors.ErrUnsupported)
	assert.Empty(t, store.take())

	opener, ok := disk.(fs.FileOpener)
	require.True(t, ok)
	content, err := opener.OpenFile(t.Context(), "notes.txt")
	require.NoError(t, err)
	assert.Equal(t, int64(10), content.Size)
	assert.Equal(t, "234", readPart(t, content, 2, 3))
	assert.Equal(t, []string{"HEAD /bucket/root/notes.txt ", "GET /bucket/root/notes.txt bytes=2-4"}, store.take())
	for _, name := range []string{"missing.txt", "../other/notes.txt"} {
		_, err = opener.OpenFile(t.Context(), name)
		require.ErrorIs(t, err, iofs.ErrNotExist, name)
	}

	store.mu.Lock()
	store.fail = true
	store.mu.Unlock()
	_, err = opener.OpenFile(t.Context(), "notes.txt")
	require.Error(t, err)
	assert.NotErrorIs(t, err, iofs.ErrNotExist)
}

func TestPrivateS3SendsNoACL(t *testing.T) {
	disk, store := newS3Store(t, false)
	// The store answers the check after the upload with another size, which does not matter.
	_, _ = disk.PutReader(context.Background(), strings.NewReader("0123456789"), 10, "", "notes.txt")
	assert.NotEmpty(t, store.take())
	assert.Empty(t, store.acls)
}
