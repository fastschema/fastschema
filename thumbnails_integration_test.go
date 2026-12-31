package fastschema_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const thumbnailSettings = `{
	"thumbnails": {"sizes": {"small": {"width": 40, "height": 40}, "square": {"width": 20, "height": 20, "fit": "cover"}}},`

func newThumbnailApp(t *testing.T) *privateFilesApp {
	t.Helper()
	return newPrivateFilesApp(t, strings.Replace(privateStorage, "{", thumbnailSettings, 1))
}

func testPicture(width, height int, alpha uint8) *image.NRGBA {
	picture := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			picture.SetNRGBA(x, y, color.NRGBA{uint8(x), uint8(y), 100, alpha})
		}
	}
	return picture
}

func jpegFile(t testing.TB, width, height int) string {
	t.Helper()
	var file bytes.Buffer
	require.NoError(t, jpeg.Encode(&file, testPicture(width, height, 255), nil))
	return file.String()
}

func pngFile(t testing.TB, width, height int, alpha uint8) string {
	t.Helper()
	var file bytes.Buffer
	require.NoError(t, png.Encode(&file, testPicture(width, height, alpha)))
	return file.String()
}

func gifFile(t testing.TB, width, height int) string {
	t.Helper()
	var file bytes.Buffer
	require.NoError(t, gif.Encode(&file, testPicture(width, height, 255), nil))
	return file.String()
}

func thumbnailOf(file map[string]any, size string) string {
	links, _ := file["thumbnails"].(map[string]any)
	link, _ := links[size].(string)
	return link
}

// storedThumbnails returns the names of the stored copies of a disk.
func (a *privateFilesApp) storedThumbnails(disk string) []string {
	a.t.Helper()
	names := []string{}
	root := filepath.Join(a.Disk(disk).Root(), ".thumbnails")
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			names = append(names, filepath.Base(path))
		}
		return nil
	})
	require.NoError(a.t, err)
	return names
}

func TestThumbnailsOfPublicFile(t *testing.T) {
	a := newThumbnailApp(t)
	file := a.uploadFile("", "photo.jpg", jpegFile(t, 200, 100))
	link := thumbnailOf(file, "small")
	require.Contains(t, link, "http://localhost:8000/api/file/thumbnail/"+file["id"].(string)+"/small?", file)
	assert.NotContains(t, link, "expires=")
	assert.Empty(t, a.storedThumbnails("public"), "an upload makes no thumbnails")

	for range 2 {
		resp := a.open(link)
		require.Equal(t, 200, resp.status, resp.body)
		assert.Equal(t, "image/jpeg", resp.header.Get("Content-Type"))
		assert.Equal(t, "nosniff", resp.header.Get("X-Content-Type-Options"))
		assert.Equal(t, "public, max-age=2592000", resp.header.Get("Cache-Control"))
		assert.NotEmpty(t, resp.header.Get("ETag"))
		config, format, err := image.DecodeConfig(strings.NewReader(resp.body))
		require.NoError(t, err)
		assert.Equal(t, "jpeg", format)
		assert.Equal(t, []int{40, 20}, []int{config.Width, config.Height})

		unchanged := a.open(link, "If-None-Match", resp.header.Get("ETag"))
		assert.Equal(t, 304, unchanged.status)
		assert.Empty(t, unchanged.body)
		head := a.request(http.MethodHead, link)
		assert.Equal(t, 200, head.status)
		assert.Equal(t, resp.header.Get("Content-Length"), head.header.Get("Content-Length"))
		assert.Equal(t, resp.header.Get("ETag"), head.header.Get("ETag"))
	}
	assert.Len(t, a.storedThumbnails("public"), 1)

	resp := a.open(thumbnailOf(file, "square"))
	require.Equal(t, 200, resp.status, resp.body)
	config, _, err := image.DecodeConfig(strings.NewReader(resp.body))
	require.NoError(t, err)
	assert.Equal(t, []int{20, 20}, []int{config.Width, config.Height})
}

func TestThumbnailsInContent(t *testing.T) {
	a := newThumbnailApp(t)
	ids := []any{}
	for _, disk := range []string{"", "?disk=documents"} {
		file := a.uploadFile(disk, "photo.png", pngFile(t, 100, 100, 128))
		id := file["id"].(string)
		ids = append(ids, map[string]any{"id": id})
		resp := a.send("GET", "/api/content/file/"+id, a.user, nil)
		require.Equal(t, 200, resp.status, resp.body)
		assert.Equal(t, file["thumbnails"], resp.get("thumbnails"))
		opened := a.open(resp.text("thumbnails", "small"))
		assert.Equal(t, 200, opened.status, opened.body)
		assert.Equal(t, "image/png", opened.header.Get("Content-Type"))
	}
	text := a.uploadFile("", "notes.txt", "Some notes")
	assert.NotContains(t, text, "thumbnails")
	ids = append(ids, map[string]any{"id": text["id"]})

	resp := a.send("POST", "/api/content/article", a.user, map[string]any{"title": "First", "attachments": ids})
	require.Equal(t, 200, resp.status, resp.body)
	article := resp.text("id")
	for _, address := range []string{
		"/api/content/file", "/api/content/article?select=attachments", "/api/content/article/" + article + "?select=attachments",
	} {
		resp = a.send("GET", address, a.user, nil)
		require.Equal(t, 200, resp.status, resp.body)
		assert.Equal(t, 2, strings.Count(resp.body, `"thumbnails"`), resp.body)
		assert.Equal(t, 3, strings.Count(resp.body, `"url"`), resp.body)
	}

	// An external file has no thumbnails, and the app must not request it.
	resp = a.send("POST", "/api/content/file", a.user, map[string]any{
		"disk": "public", "name": "a.png", "path": "https://example.com/a.png", "type": "image/png", "size": 1,
		"owner_id": text["owner_id"],
	})
	require.Equal(t, 200, resp.status, resp.body)
	resp = a.send("GET", "/api/content/file/"+resp.text("id"), a.user, nil)
	assert.Equal(t, "https://example.com/a.png", resp.text("url"))
	assert.NotContains(t, resp.body, "thumbnails")
}

func TestThumbnailsOfPrivateFile(t *testing.T) {
	a := newThumbnailApp(t)
	file := a.uploadFile("?disk=documents", "photo.jpg", jpegFile(t, 200, 100))
	other := a.uploadFile("?disk=documents", "other.jpg", jpegFile(t, 100, 100))
	public := a.uploadFile("", "public.jpg", jpegFile(t, 100, 100))
	link, original := thumbnailOf(file, "small"), file["url"].(string)
	require.Contains(t, link, "expires=", file)
	resp := a.open(link)
	require.Equal(t, 200, resp.status, resp.body)
	assert.Greater(t, maxAge(t, resp.header.Get("Cache-Control")), 0)
	assert.Equal(t, "no-referrer", resp.header.Get("Referrer-Policy"))

	parsed, err := url.Parse(link)
	require.NoError(t, err)
	query := "?" + parsed.RawQuery
	originalQuery := original[strings.Index(original, "?"):]
	base := "http://localhost:8000/api/file/"
	for name, changed := range map[string]string{
		"original":        base + "content/" + file["id"].(string) + query,
		"other size":      strings.Replace(link, "/small?", "/square?", 1),
		"unknown size":    strings.Replace(link, "/small?", "/large?", 1),
		"other file":      strings.Replace(link, file["id"].(string), other["id"].(string), 1),
		"link of file":    base + "thumbnail/" + file["id"].(string) + "/small" + originalQuery,
		"later":           changeLink(t, link, "expires", "99999999999"),
		"without expiry":  changeLink(t, link, "expires", ""),
		"wrong signature": changeLink(t, link, "signature", "x"),
		"no signature":    changeLink(t, link, "signature", ""),
		"like public":     strings.Replace(thumbnailOf(public, "small"), public["id"].(string), file["id"].(string), 1),
		"public by link":  strings.Replace(link, file["id"].(string), public["id"].(string), 1),
	} {
		resp := a.open(changed)
		assert.Contains(t, []int{403, 404}, resp.status, name)
		assert.Equal(t, "no-store", resp.header.Get("Cache-Control"), name)
	}
	assert.Len(t, a.storedThumbnails("documents"), 1)
}

func TestThumbnailLinkOfFileThatBecomesPrivate(t *testing.T) {
	a := newThumbnailApp(t)
	file := a.uploadFile("", "photo.jpg", jpegFile(t, 100, 100))
	link := thumbnailOf(file, "small")
	require.Equal(t, 200, a.open(link).status)
	files := db.Builder[*entity.Entity](a.DB(), "file").Where(db.EQ("id", file["id"]))
	// The image exists at each place, so only the link can be the reason for the answer.
	a.copyFile(file, "documents", file["path"].(string))
	a.copyFile(file, "public", "2026/01/other.jpg")
	for _, change := range []*entity.Entity{
		entity.New().Set("disk", "documents"), entity.New().Set("disk", "public").Set("path", "2026/01/other.jpg"),
	} {
		_, err := files.Update(context.Background(), change)
		require.NoError(t, err)
		assert.Equal(t, 404, a.open(link).status)
	}
}

func (a *privateFilesApp) copyFile(file map[string]any, disk, path string) {
	a.t.Helper()
	content, err := os.ReadFile(filepath.Join(a.Disk(file["disk"].(string)).Root(), file["path"].(string)))
	require.NoError(a.t, err)
	name := filepath.Join(a.Disk(disk).Root(), path)
	require.NoError(a.t, os.MkdirAll(filepath.Dir(name), 0o755))
	require.NoError(a.t, os.WriteFile(name, content, 0o600))
}

// A link to a private thumbnail does not say where the file is.
func TestThumbnailLinkOfPrivateFileThatMoves(t *testing.T) {
	a := newThumbnailApp(t)
	file := a.uploadFile("?disk=documents", "photo.jpg", jpegFile(t, 100, 100))
	link := thumbnailOf(file, "small")
	require.Equal(t, 200, a.open(link).status)
	for _, place := range [][2]string{{"documents", ".thumbnails/a.jpg"}, {"public", "a.jpg"}} {
		a.copyFile(file, place[0], place[1])
		// The record can be older than the setting, so no hook has checked its path.
		_, err := a.DB().Exec(context.Background(), "UPDATE files SET disk = ?, path = ?", place[0], place[1])
		require.NoError(t, err)
		assert.Equal(t, 404, a.open(link).status, place)
	}
}

func TestThumbnailLinkOfAnotherSize(t *testing.T) {
	a := newThumbnailApp(t)
	link := thumbnailOf(a.uploadFile("", "photo.jpg", jpegFile(t, 100, 100)), "small")
	assert.Equal(t, 404, a.open(strings.Replace(link, "/small?", "/square?", 1)).status)
	assert.Empty(t, a.storedThumbnails("public"))
	assert.Equal(t, 200, a.open(link).status)
}

func TestThumbnailLinkExpires(t *testing.T) {
	a := newPrivateFilesApp(t, strings.Replace(privateStorage, "{", thumbnailSettings+`"link_lifetime": 2,`, 1))
	link := thumbnailOf(a.uploadFile("?disk=documents", "photo.jpg", jpegFile(t, 100, 100)), "small")
	require.Equal(t, 200, a.open(link).status, "it works for more than a second")
	parsed, err := url.Parse(link)
	require.NoError(t, err)
	expires, err := strconv.ParseInt(parsed.Query().Get("expires"), 10, 64)
	require.NoError(t, err)
	time.Sleep(time.Until(time.Unix(expires, 0)) + 10*time.Millisecond)
	resp := a.open(link)
	assert.Equal(t, 403, resp.status)
	assert.Equal(t, "no-store", resp.header.Get("Cache-Control"))
}

// The work uses the database and the disks, so it must end before the app does.
func TestShutdownStopsThumbnails(t *testing.T) {
	a := newThumbnailApp(t)
	content := jpegFile(t, 3000, 2000)
	var requests sync.WaitGroup
	for range 10 {
		link := thumbnailOf(a.uploadFile("", "photo.jpg", content), "small")
		requests.Go(func() { a.open(link) })
	}
	isWorking := func() bool {
		stacks := make([]byte, 4<<20)
		return bytes.Contains(stacks[:runtime.Stack(stacks, true)], []byte("file.(*thumbnails).make"))
	}
	require.Eventually(t, isWorking, 10*time.Second, time.Millisecond)
	require.NoError(t, a.Shutdown())
	assert.False(t, isWorking())
	requests.Wait()
}

func TestThumbnailsAreDeletedWithFile(t *testing.T) {
	a := newThumbnailApp(t)
	for _, tt := range []struct{ disk, method, address string }{
		{"public", "DELETE", "/api/file"}, {"documents", "DELETE", "/api/content/file/"},
		{"public", "DELETE", "/api/content/file/delete"},
	} {
		file := a.uploadFile("?disk="+tt.disk, "photo.jpg", jpegFile(t, 200, 100))
		kept := a.uploadFile("?disk="+tt.disk, "kept.jpg", jpegFile(t, 200, 100))
		link := thumbnailOf(file, "small")
		for _, link := range []string{link, thumbnailOf(file, "square"), thumbnailOf(kept, "small")} {
			require.Equal(t, 200, a.open(link).status)
		}
		stored := len(a.storedThumbnails(tt.disk))
		original := filepath.Join(a.Disk(tt.disk).Root(), file["path"].(string))
		require.FileExists(t, original)
		address, body := tt.address, any([]any{file["id"]})
		if tt.disk == "documents" {
			address, body = address+file["id"].(string), nil
		} else if strings.Contains(address, "/content/") {
			address, body = address+"?filter="+url.QueryEscape(`{"id":"`+file["id"].(string)+`"}`), nil
		}
		resp := a.send(tt.method, address, a.user, body)
		require.Equal(t, 200, resp.status, resp.body)
		assert.Equal(t, 404, a.open(link).status)
		assert.Len(t, a.storedThumbnails(tt.disk), stored-2)
		assert.NoFileExists(t, original)
		assert.Equal(t, 200, a.open(thumbnailOf(kept, "small")).status)
	}
}

func TestThumbnailsOfTrashedFile(t *testing.T) {
	a := newThumbnailApp(t)
	for _, disk := range []string{"public", "documents"} {
		file := a.uploadFile("?disk="+disk, "photo.jpg", jpegFile(t, 200, 100))
		link := thumbnailOf(file, "small")
		require.Equal(t, 200, a.open(link).status)
		_, err := db.Builder[*entity.Entity](a.DB(), "file").Where(db.EQ("id", file["id"])).
			Update(context.Background(), entity.New().Set("deleted_at", "2026-01-01T00:00:00Z"))
		require.NoError(t, err)
		assert.Equal(t, 404, a.open(link).status, disk)
	}
}

func TestThumbnailOfBadSource(t *testing.T) {
	a := newThumbnailApp(t)
	picture := pngFile(t, 200, 100, 255)
	for name, content := range map[string]string{
		"truncated": picture[:len(picture)/2], "header only": picture[:40],
	} {
		file := a.uploadFile("", "photo.png", content)
		require.Equal(t, "image/png", file["type"], name)
		for range 2 {
			resp := a.open(thumbnailOf(file, "small"))
			assert.Equal(t, 422, resp.status, name)
			assert.Equal(t, "no-store", resp.header.Get("Cache-Control"))
			assert.NotContains(t, resp.body, "png:")
		}
	}
	assert.Empty(t, a.storedThumbnails("public"))

	file := a.uploadFile("", "photo.jpg", jpegFile(t, 100, 100))
	require.NoError(t, a.Disk("public").Delete(context.Background(), file["path"].(string)))
	assert.Equal(t, 404, a.open(thumbnailOf(file, "small")).status)
}

func TestThumbnailReservedDirectory(t *testing.T) {
	a := newThumbnailApp(t)
	file := a.uploadFile("", "photo.jpg", jpegFile(t, 100, 100))
	for _, path := range []string{".thumbnails/a.jpg", "/.thumbnails/a.jpg", "a/../.THUMBNAILS/a.jpg", `.thumbnails.\a.jpg`} {
		record := map[string]any{"disk": "public", "name": "a.jpg", "path": path, "type": "image/jpeg", "size": 1, "owner_id": file["owner_id"]}
		resp := a.send("POST", "/api/content/file", a.root, record)
		assert.Equal(t, 422, resp.status, path+resp.body)
		resp = a.send("PUT", "/api/content/file/"+file["id"].(string), a.root, map[string]any{"path": path})
		assert.Equal(t, 422, resp.status, path+resp.body)
		resp = a.send("PUT", "/api/content/file/"+file["id"].(string), a.root, map[string]any{"$set": map[string]any{"path": path}})
		assert.Equal(t, 422, resp.status, path+resp.body)
	}
}

func TestThumbnailsInConfig(t *testing.T) {
	a := newThumbnailApp(t)
	resp := a.send("GET", "/api/config", a.root, nil)
	require.Equal(t, 200, resp.status)
	assert.Equal(t, map[string]any{
		"small":  map[string]any{"width": 40.0, "height": 40.0, "fit": "inside"},
		"square": map[string]any{"width": 20.0, "height": 20.0, "fit": "cover"},
	}, resp.get("thumbnails"))
}

func TestThumbnailsAreOffByDefault(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	file := a.uploadFile("", "photo.jpg", jpegFile(t, 100, 100))
	assert.NotContains(t, file, "thumbnails")
	id := file["id"].(string)
	for _, address := range []string{"/api/content/file", "/api/content/file/" + id, "/api/config"} {
		resp := a.send("GET", address, a.root, nil)
		require.Equal(t, 200, resp.status, resp.body)
		assert.NotContains(t, resp.body, "thumbnail", address)
	}
	assert.Equal(t, 404, a.send("GET", "/api/file/thumbnail/"+id+"/small?signature=x", "", nil).status)
	resp := a.send("POST", "/api/content/file", a.root, map[string]any{
		"disk": "public", "name": "a.jpg", "path": ".thumbnails/a.jpg", "type": "image/jpeg", "size": 1,
		"owner_id": file["owner_id"],
	})
	assert.Equal(t, 200, resp.status, resp.body)
}

func TestStorageThumbnailMistakes(t *testing.T) {
	sizes := map[string]any{}
	for _, name := range "abcdefghijk" {
		sizes[string(name)] = map[string]any{"width": 10}
	}
	eleven, err := json.Marshal(sizes)
	require.NoError(t, err)
	for settings, message := range map[string]string{
		`{}`:                                                 "sizes",
		`{"sizes": {}}`:                                      "sizes",
		`{"sizes": {"a b": {"width": 10}}}`:                  "a b",
		`{"sizes": {"a": {}}}`:                               "width",
		`{"sizes": {"a": null}}`:                             "width",
		`{"size": {}}`:                                       "size",
		`{"sizes": {"a": {"w": 1}}}`:                         "w",
		`{"sizes": {"a": {"width": -1}}}`:                    "4096",
		`{"sizes": {"a": {"width": 4097}}}`:                  "4096",
		`{"sizes": {"a": {"width": 10, "fit": "fill"}}}`:     "fill",
		`{"sizes": {"a": {"width": 10, "fit": "cover"}}}`:    "cover",
		`{"sizes": {"a": {"width": 10}}, "max_pixels": -1}`:  "max_pixels",
		`{"sizes": {"a": {"width": 10}}, "concurrency": -1}`: "concurrency",
		`{"sizes": ` + string(eleven) + `}`:                  "10",
	} {
		t.Run(settings, func(t *testing.T) {
			_, err := newEnvApp(t, map[string]string{"STORAGE": `{"thumbnails": ` + settings + `}`})
			require.ErrorContains(t, err, message)
			assert.ErrorContains(t, err, "thumbnails")
		})
	}
	for _, settings := range []string{`null`, `{"sizes": {"a": {"height": 4096}}, "max_pixels": 1000}`} {
		_, err := newEnvApp(t, map[string]string{"STORAGE": `{"thumbnails": ` + settings + `}`})
		require.NoError(t, err)
	}
}

func TestAppThumbnailURL(t *testing.T) {
	a := newThumbnailApp(t)
	for _, disk := range []string{"public", "documents"} {
		record := a.uploadFile("?disk="+disk, "photo.jpg", jpegFile(t, 100, 100))
		content, err := json.Marshal(record)
		require.NoError(t, err)
		file := &fs.File{}
		require.NoError(t, json.Unmarshal(content, file))
		link, err := a.ThumbnailURL(file, "small")
		require.NoError(t, err)
		assert.Equal(t, 200, a.open(link).status)

		for _, change := range []func(file *fs.File){
			func(file *fs.File) { file.Type = "text/plain" }, func(file *fs.File) { file.Path = "https://example.com/a.jpg" },
			func(file *fs.File) { file.ID = uuid.Nil }, func(file *fs.File) { file.Path = "" },
			func(file *fs.File) { file.Disk = "nothing" }, func(file *fs.File) { file.Path = ".thumbnails/a.jpg" },
		} {
			changed := *file
			change(&changed)
			_, err = a.ThumbnailURL(&changed, "small")
			require.Error(t, err)
		}
		_, err = a.ThumbnailURL(file, "large")
		require.ErrorContains(t, err, "large")
	}
	_, err := a.ThumbnailURL(nil, "small")
	require.Error(t, err)
	_, err = newPrivateFilesApp(t, privateStorage).ThumbnailURL(&fs.File{}, "small")
	require.Error(t, err)
}
