package fastschema_test

import (
	"context"
	"errors"
	"fmt"
	iofs "io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const storeURL = "https://store.example.com/bucket/object?X-Signature=of-the-store"

// storeDisk is a private disk whose store can send the files itself.
type storeDisk struct {
	fs.Disk
	fs.FileOpener
	err   error
	calls []signCall
}

type signCall struct {
	path     string
	header   fs.FileHeader
	lifetime time.Duration
}

func (d *storeDisk) IsPrivate() bool { return true }

func (d *storeDisk) SignFileURL(_ context.Context, path string, header fs.FileHeader, lifetime time.Duration) (string, error) {
	d.calls = append(d.calls, signCall{path, header, lifetime})
	return storeURL, d.err
}

// useStore replaces the disk "documents".
func (a *privateFilesApp) useStore() *storeDisk {
	a.t.Helper()
	for i, disk := range a.Disks() {
		if disk.Name() == "documents" {
			store := &storeDisk{Disk: disk, FileOpener: disk.(fs.FileOpener)}
			a.Disks()[i] = store
			return store
		}
	}
	a.t.Fatal("no disk with the name documents")
	return nil
}

func maxAge(t *testing.T, cacheControl string) int {
	t.Helper()
	value, ok := strings.CutPrefix(cacheControl, "private, max-age=")
	require.True(t, ok, cacheControl)
	seconds, err := strconv.Atoi(value)
	require.NoError(t, err)
	return seconds
}

func TestPrivateFileRedirect(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	store := a.useStore()
	file := a.uploadFile("?disk=documents", "notes.txt", "Some notes")
	link := file["url"].(string)
	assert.Empty(t, store.calls, "making a link must not ask the store")

	resp := a.open(link)
	require.Equal(t, http.StatusFound, resp.status, resp.body)
	assert.Equal(t, storeURL, resp.header.Get("Location"))
	assert.Equal(t, "private, max-age=30", resp.header.Get("Cache-Control"))
	assert.Equal(t, "nosniff", resp.header.Get("X-Content-Type-Options"))
	assert.Equal(t, "no-referrer", resp.header.Get("Referrer-Policy"))
	assert.NotContains(t, resp.body, "notes")

	require.Len(t, store.calls, 1)
	call := store.calls[0]
	assert.Equal(t, file["path"], call.path)
	assert.Equal(t, time.Minute, call.lifetime)
	assert.Equal(t, "text/plain; charset=utf-8", call.header.ContentType)
	assert.Equal(t, "inline; filename=notes.txt", call.header.ContentDisposition)
	parsed, err := url.Parse(link)
	require.NoError(t, err)
	expires, err := strconv.ParseInt(parsed.Query().Get("expires"), 10, 64)
	require.NoError(t, err)
	assert.InDelta(t, expires-time.Now().Unix(), maxAge(t, call.header.CacheControl), 5)

	require.Equal(t, http.StatusFound, a.open(link+"&download=1").status)
	assert.Equal(t, "attachment; filename=notes.txt", store.calls[1].header.ContentDisposition)

	// The URL of the store works only for GET.
	resp = a.request(http.MethodHead, link)
	assert.Equal(t, 200, resp.status)
	assert.Equal(t, "10", resp.header.Get("Content-Length"))
	assert.Empty(t, resp.header.Get("Location"))
	assert.Len(t, store.calls, 2)

	assert.Equal(t, 403, a.open(changeLink(t, link, "signature", "x")).status)
	assert.Len(t, store.calls, 2)
}

// A page that a browser runs must not get its own type from the store.
func TestPrivateFileRedirectOfActiveContent(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	store := a.useStore()
	file := a.uploadFile("?disk=documents", "a.txt", "content")
	_, err := db.Builder[*entity.Entity](a.DB(), "file").Where(db.EQ("id", file["id"])).
		Update(context.Background(), entity.New().Set("name", "a.svg").Set("type", "image/svg+xml"))
	require.NoError(t, err)
	require.Equal(t, http.StatusFound, a.open(file["url"].(string)).status)
	assert.Equal(t, "application/octet-stream", store.calls[0].header.ContentType)
	assert.Equal(t, "attachment; filename=a.svg", store.calls[0].header.ContentDisposition)
}

func TestPrivateFileRedirectOfShortLink(t *testing.T) {
	a := newPrivateFilesApp(t, strings.Replace(privateStorage, "{", `{"link_lifetime": 20,`, 1))
	a.useStore()
	resp := a.open(a.uploadFile("?disk=documents", "notes.txt", "Some notes")["url"].(string))
	require.Equal(t, http.StatusFound, resp.status, resp.body)
	assert.LessOrEqual(t, maxAge(t, resp.header.Get("Cache-Control")), 20)
}

func TestPrivateFileStoreErrors(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	store := a.useStore()
	link := a.uploadFile("?disk=documents", "notes.txt", "Some notes")["url"].(string)

	store.err = fmt.Errorf("proxy: %w", errors.ErrUnsupported)
	resp := a.open(link)
	assert.Equal(t, 200, resp.status)
	assert.Equal(t, "Some notes", resp.body)

	for status, err := range map[int]error{
		404: fmt.Errorf("secret-bucket: %w", iofs.ErrNotExist),
		500: errors.New("secret-bucket is not reachable"),
	} {
		store.err = err
		resp = a.open(link)
		assert.Equal(t, status, resp.status)
		assert.Equal(t, "no-store", resp.header.Get("Cache-Control"))
		assert.Empty(t, resp.header.Get("Location"))
		assert.NotContains(t, resp.body, "secret-bucket")
	}
}

func TestPublicFilesOfAppWithPrivateDisk(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	file := a.uploadFile("", "public.txt", "Public notes")
	id, address := file["id"].(string), "http://localhost:8000/files/"+file["path"].(string)
	resp := a.send("POST", "/api/content/article", a.user, map[string]any{
		"title": "With a file", "attachments": []any{map[string]any{"id": id}},
	})
	require.Equal(t, 200, resp.status, resp.body)
	article := resp.text("id")

	assert.Equal(t, address, file["url"])
	for path, value := range map[string][]any{
		"/api/content/file":       {"items", 0, "url"},
		"/api/content/file/" + id: {"url"},
		"/api/content/article/" + article + "?select=attachments": {"attachments", 0, "url"},
	} {
		resp = a.send("GET", path, a.user, nil)
		require.Equal(t, 200, resp.status, resp.body)
		assert.Equal(t, address, resp.get(value...), path)
	}

	// A valid signature opens only files that are on a private disk now.
	link, err := a.FileURL(&fs.File{ID: uuid.MustParse(id), Disk: "documents", Path: file["path"].(string)}, false)
	require.NoError(t, err)
	resp = a.open(link)
	assert.Equal(t, 404, resp.status, resp.body)
	assert.Equal(t, "no-store", resp.header.Get("Cache-Control"))
}
