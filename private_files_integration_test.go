package fastschema_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const articleWithFilesSchema = `{
	"name": "article", "namespace": "articles", "label_field": "title",
	"fields": [
		{"type": "string", "name": "title", "label": "Title", "sortable": true},
		{"type": "file", "name": "attachments", "label": "Attachments", "optional": true, "is_multiple": true,
			"relation": {"schema": "file", "field": "articles", "type": "m2m", "owner": true, "optional": true}}
	]
}`

const privateStorage = `{
	"default_disk": "public",
	"disks": [
		{"name": "public", "driver": "local", "root": "./public", "public_path": "/files", "base_url": "http://localhost:8000/files"},
		{"name": "documents", "driver": "local", "root": "./documents", "private": true},
		{"name": "archive", "driver": "local", "root": "./archive"}
	]
}`

type privateFilesApp struct {
	*apiKeyApp
	reader *fs.Role
}

func newPrivateFilesApp(t *testing.T, storage string, change ...func(app *fastschema.App)) *privateFilesApp {
	t.Helper()
	a := newAPIKeyApp(t, func(app *fastschema.App, config *fs.Config) {
		if app != nil {
			for _, change := range change {
				change(app)
			}
			return
		}
		config.StorageConfig = &fs.StorageConfig{}
		require.NoError(t, json.Unmarshal([]byte(storage), config.StorageConfig))
	})
	resp := a.send("POST", "/api/schema", a.root, json.RawMessage(articleWithFilesSchema))
	require.Equal(t, 200, resp.status, resp.body)
	return &privateFilesApp{apiKeyApp: a, reader: a.createRole("reader")}
}

// uploadFile uploads one file and returns its record.
func (a *privateFilesApp) uploadFile(query, name, content string) map[string]any {
	a.t.Helper()
	resp := a.uploadContent(query, a.user, name, content, nil)
	require.Equal(a.t, 200, resp.status, resp.body)
	file, ok := resp.get("success", 0).(map[string]any)
	require.True(a.t, ok, resp.body)
	return file
}

func (a *privateFilesApp) uploadContent(query, token, name, content string, fields map[string]string) apiKeyResponse {
	a.t.Helper()
	body := new(bytes.Buffer)
	form := multipart.NewWriter(body)
	for field, value := range fields {
		require.NoError(a.t, form.WriteField(field, value))
	}
	part, err := form.CreateFormFile("file", name)
	require.NoError(a.t, err)
	_, err = io.WriteString(part, content)
	require.NoError(a.t, err)
	require.NoError(a.t, form.Close())
	req := httptest.NewRequest(http.MethodPost, "/api/file/upload"+query, body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return a.do(req)
}

// open sends a request without a login to a link.
func (a *privateFilesApp) open(link string, headers ...string) apiKeyResponse {
	a.t.Helper()
	return a.request(http.MethodGet, link, headers...)
}

func (a *privateFilesApp) request(method, link string, headers ...string) apiKeyResponse {
	a.t.Helper()
	parsed, err := url.Parse(link)
	require.NoError(a.t, err)
	return a.send(method, parsed.RequestURI(), "", nil, headers...)
}

// changeLink returns the link with other parameters. An empty value removes one.
func changeLink(t *testing.T, link string, params ...string) string {
	t.Helper()
	parsed, err := url.Parse(link)
	require.NoError(t, err)
	query := parsed.Query()
	for i := 0; i < len(params); i += 2 {
		query.Set(params[i], params[i+1])
		if params[i+1] == "" {
			query.Del(params[i])
		}
	}
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func TestPrivateFileUploadAndLink(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	file := a.uploadFile("?disk=documents", "notes.txt", "Some private notes")
	assert.Equal(t, "documents", file["disk"])
	link, _ := file["url"].(string)
	require.Contains(t, link, "http://localhost:8000/api/file/content/"+file["id"].(string)+"?")
	assert.Contains(t, link, "expires=")
	assert.Contains(t, link, "signature=")

	resp := a.open(link)
	require.Equal(t, 200, resp.status, resp.body)
	assert.Equal(t, "Some private notes", resp.body)
	assert.Equal(t, "text/plain; charset=utf-8", resp.header.Get("Content-Type"))
	assert.Equal(t, `inline; filename=notes.txt`, resp.header.Get("Content-Disposition"))
	assert.Equal(t, "nosniff", resp.header.Get("X-Content-Type-Options"))
	assert.Equal(t, "sandbox", resp.header.Get("Content-Security-Policy"))
	assert.Equal(t, "no-referrer", resp.header.Get("Referrer-Policy"))
	maxAge, found := strings.CutPrefix(resp.header.Get("Cache-Control"), "private, max-age=")
	assert.True(t, found, resp.header.Get("Cache-Control"))
	seconds, err := strconv.Atoi(maxAge)
	require.NoError(t, err)
	assert.Greater(t, seconds, 0)
	assert.LessOrEqual(t, seconds, 600)

	// The path alone opens nothing.
	path := file["path"].(string)
	for _, address := range []string{
		"/files/" + path, "/documents/" + path, "/" + path, "/api/file/content/" + file["id"].(string),
		"/api/file/content/" + path,
	} {
		assert.NotEqual(t, 200, a.send("GET", address, "", nil).status, address)
	}

	// The default disk is as before.
	public := a.uploadFile("", "notes.txt", "Some public notes")
	assert.Equal(t, "public", public["disk"])
	assert.Equal(t, "http://localhost:8000/files/"+public["path"].(string), public["url"])
	assert.Equal(t, public["url"], a.uploadedURL("?disk=public", "notes.txt", public["path"].(string)))
}

// uploadedURL uploads to the default disk by its name. Only the path differs.
func (a *privateFilesApp) uploadedURL(query, name, path string) any {
	file := a.uploadFile(query, name, "x")
	return strings.Replace(file["url"].(string), file["path"].(string), path, 1)
}

func TestPrivateFileUploadToOtherDisk(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	for _, query := range []string{"?disk=archive", "?disk=nothing", "?disk=", "?disk=Documents", "?disk=../documents"} {
		resp := a.uploadContent(query, a.user, "notes.txt", "x", nil)
		assert.Equal(t, 422, resp.status, query)
		for _, name := range []string{"public", "documents", "archive"} {
			assert.NotContains(t, strings.ToLower(resp.body), name, query)
		}
	}

	// Without an error, the file would be public although its sender wants it to be private.
	resp := a.uploadContent("", a.user, "notes.txt", "x", map[string]string{"disk": "documents"})
	assert.Equal(t, 422, resp.status, resp.body)
	count, err := db.Builder[*fs.File](a.DB()).Count(context.Background())
	require.NoError(t, err)
	assert.Zero(t, count)
}

func TestPrivateFileChangedLinks(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	file := a.uploadFile("?disk=documents", "notes.txt", "Some private notes")
	other := a.uploadFile("?disk=documents", "other.txt", "Other notes")
	public := a.uploadFile("", "public.txt", "Public notes")
	link, _ := file["url"].(string)
	require.NotEmpty(t, link)
	parsed, err := url.Parse(link)
	require.NoError(t, err)
	expires, err := strconv.ParseInt(parsed.Query().Get("expires"), 10, 64)
	require.NoError(t, err)
	signature := parsed.Query().Get("signature")
	require.NotEmpty(t, signature)

	texts := map[string]bool{}
	for name, changed := range map[string]string{
		"later":             changeLink(t, link, "expires", strconv.FormatInt(expires+1, 10)),
		"earlier":           changeLink(t, link, "expires", strconv.FormatInt(expires-1, 10)),
		"same number":       changeLink(t, link, "expires", "0"+strconv.FormatInt(expires, 10)),
		"no expiry":         changeLink(t, link, "expires", ""),
		"expiry is a text":  changeLink(t, link, "expires", "never"),
		"no signature":      changeLink(t, link, "signature", ""),
		"wrong signature":   changeLink(t, link, "signature", strings.Repeat("A", len(signature))),
		"cut signature":     changeLink(t, link, "signature", signature[:len(signature)-1]),
		"longer signature":  changeLink(t, link, "signature", signature+"A"),
		"other file":        strings.Replace(link, file["id"].(string), other["id"].(string), 1),
		"public file":       strings.Replace(link, file["id"].(string), public["id"].(string), 1),
		"missing file":      strings.Replace(link, file["id"].(string), "0198c0de-0000-7000-8000-000000000000", 1),
		"no ID":             strings.Replace(link, file["id"].(string), "notes.txt", 1),
		"expired and valid": changeLink(t, link, "expires", "1"),
		"other download":    changeLink(t, link, "download", "true"),
	} {
		resp := a.open(changed)
		assert.Equal(t, 403, resp.status, name)
		assert.NotContains(t, resp.body, "notes", name)
		assert.Equal(t, "no-store", resp.header.Get("Cache-Control"), name)
		texts[resp.body] = true
	}
	assert.Len(t, texts, 1, "the answer must not tell what is wrong")
	assert.Equal(t, 200, a.open(link).status)
	assert.Equal(t, 200, a.open(other["url"].(string)).status)

	// The viewer of a file can save it, too.
	resp := a.open(link + "&download=1")
	assert.Equal(t, 200, resp.status)
	assert.Equal(t, "attachment; filename=notes.txt", resp.header.Get("Content-Disposition"))
}

func TestPrivateFileLinksInContent(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	file := a.uploadFile("?disk=documents", "notes.txt", "Some private notes")
	id := file["id"].(string)
	resp := a.send("POST", "/api/content/article", a.user, map[string]any{
		"title": "First", "attachments": []any{map[string]any{"id": id}},
	})
	require.Equal(t, 200, resp.status, resp.body)
	assert.NotContains(t, resp.body, "signature=")
	article := resp.text("id")
	users := a.send("GET", `/api/content/user?filter={"username":"user"}`, a.root, nil)
	owner := users.text("items", 0, "id")
	require.NotEmpty(t, owner, users.body)
	resp = a.send("PUT", "/api/content/user/"+owner, a.root, map[string]any{"avatar": map[string]any{"id": id}})
	require.Equal(t, 200, resp.status, resp.body)

	for address, path := range map[string][]any{
		"/api/content/file":                                       {"items", 0, "url"},
		"/api/content/file/" + id:                                 {"url"},
		"/api/content/file/" + id + "?select=disk,path":           {"url"},
		"/api/content/article?select=title,attachments":           {"items", 0, "attachments", 0, "url"},
		"/api/content/article/" + article + "?select=attachments": {"attachments", 0, "url"},
		"/api/content/user/" + owner + "?select=avatar":           {"avatar", "url"},
		"/api/content/user/" + owner + "?select=files":            {"files", 0, "url"},
		"/api/content/file/" + id + "?select=owner.avatar":        {"owner", "avatar", "url"},
		"/api/content/article?select=attachments.owner.avatar":    {"items", 0, "attachments", 0, "owner", "avatar", "url"},
	} {
		resp := a.send("GET", address, a.user, nil)
		require.Equal(t, 200, resp.status, resp.body)
		link := resp.text(path...)
		if assert.Contains(t, link, "signature=", address+" "+resp.body) {
			assert.Equal(t, "Some private notes", a.open(link).body, address)
		}
	}

	resp = a.send("GET", "/api/content/file/"+id+"?select=name", a.user, nil)
	require.Equal(t, 200, resp.status, resp.body)
	assert.Empty(t, resp.text("url"))
}

func TestPrivateFilePermissions(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	file := a.uploadFile("?disk=documents", "mine.txt", "Mine")
	id := file["id"].(string)
	root := a.uploadContent("?disk=documents", a.root, "root.txt", "Of the root user", nil)
	require.Equal(t, 200, root.status, root.body)

	// Guests and the role without permissions get no link.
	key, _ := a.createKey(a.reader)
	for _, token := range []string{"", key} {
		for _, address := range []string{
			"/api/content/file", "/api/content/file/" + id, "/api/content/user?select=files", "/api/file/disks", "/api/config",
		} {
			resp := a.send("GET", address, token, nil)
			assert.Contains(t, []int{401, 403}, resp.status, address)
			assert.NotContains(t, resp.body, "signature=")
			assert.NotContains(t, resp.body, "documents")
		}
		assert.Contains(t, []int{401, 403}, a.uploadContent("?disk=documents", token, "x.txt", "x", nil).status)
	}

	// A relation to a file needs the permission to read files.
	a.allow(a.reader, "api.content.user.list", "allow")
	require.NoError(t, a.UpdateCache(context.Background()))
	resp := a.send("GET", "/api/content/user?select=files", key, nil)
	assert.Equal(t, 403, resp.status, resp.body)

	// A rule decides which files are in the list, and so which links.
	a.allow(a.reader, "api.content.file.list", `let _ = $context.SetArg("filter", "{\"name\":\"mine.txt\"}"); true`)
	require.NoError(t, a.UpdateCache(context.Background()))
	resp = a.send("GET", "/api/content/file", key, nil)
	require.Equal(t, 200, resp.status, resp.body)
	assert.Equal(t, 1, strings.Count(resp.body, "signature="))
	assert.Equal(t, "Mine", a.open(resp.text("items", 0, "url")).body)
	assert.Contains(t, []int{401, 403}, a.send("GET", "/api/content/file/"+id, key, nil).status)

	// The upload permission is needed to learn the names of the disks.
	assert.Equal(t, 403, a.send("GET", "/api/file/disks", key, nil).status)
	resp = a.send("GET", "/api/file/disks", a.user, nil)
	require.Equal(t, 200, resp.status, resp.body)
	assert.Equal(t, []any{"documents"}, resp.get("private"))
	assert.NotContains(t, resp.body, "archive")
	a.allow(a.reader, "api.file.upload", "allow")
	require.NoError(t, a.UpdateCache(context.Background()))
	assert.Equal(t, 200, a.send("GET", "/api/file/disks", key, nil).status)
	assert.Equal(t, 200, a.uploadContent("?disk=documents", key, "x.txt", "x", nil).status)

	// Users cannot make a file public by changing its record.
	resp = a.send("PUT", "/api/content/file/"+id, a.user, map[string]any{"disk": "public"})
	assert.Equal(t, 403, resp.status, resp.body)
}

func TestPrivateFileHeaders(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	for _, tt := range []struct{ name, contentType, disposition, responseType string }{
		{"a.png", "image/png", "inline; filename=a.png", "image/png"},
		{"a.svg", "image/svg+xml", "attachment; filename=a.svg", "application/octet-stream"},
		{"a.txt", "text/html", "attachment; filename=a.txt", "application/octet-stream"},
		{"a.html", "text/plain", "attachment; filename=a.html", "text/plain; charset=utf-8"},
		{"a.xml", "text/xml", "attachment; filename=a.xml", "application/octet-stream"},
		{"a.js", "text/javascript", "attachment; filename=a.js", "text/javascript"},
		{"a.bin", "", "attachment; filename=a.bin", "application/octet-stream"},
		{"a.bin", "image/png\r\nX-Injected: 1", "attachment; filename=a.bin", "application/octet-stream"},
		{"a\"; filename=b.html\r\nX-Injected: 1.png", "image/png", "", "image/png"},
		{"../../b\\c.png", "image/png", "inline; filename=c.png", "image/png"},
		{"h\u00f3a \u0111\u01a1n.png", "image/png", "inline; filename*=utf-8''h%C3%B3a%20%C4%91%C6%A1n.png", "image/png"},
		{"a\u202egnp.png", "image/png", "inline; filename=a_gnp.png", "image/png"},
		{"", "image/png", "inline", "image/png"},
	} {
		file := a.uploadFile("?disk=documents", "a.txt", "content")
		_, err := db.Builder[*entity.Entity](a.DB(), "file").Where(db.EQ("id", file["id"])).
			Update(context.Background(), entity.New().Set("name", tt.name).Set("type", tt.contentType))
		require.NoError(t, err)
		resp := a.open(file["url"].(string))
		require.Equal(t, 200, resp.status, resp.body)
		assert.Empty(t, resp.header.Get("X-Injected"), tt.name)
		assert.Equal(t, tt.responseType, resp.header.Get("Content-Type"), tt.name)
		if tt.disposition != "" {
			assert.Equal(t, tt.disposition, resp.header.Get("Content-Disposition"), tt.name)
		}
		download := a.open(file["url"].(string) + "&download=1").header.Get("Content-Disposition")
		assert.True(t, strings.HasPrefix(download, "attachment"), download)
		assert.NotContains(t, download, "\n")
	}
}

func TestPrivateFileRangeAndConditions(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	link, _ := a.uploadFile("?disk=documents", "notes.txt", "0123456789")["url"].(string)
	require.NotEmpty(t, link)
	resp := a.request(http.MethodHead, link)
	assert.Equal(t, 200, resp.status)
	assert.Equal(t, "10", resp.header.Get("Content-Length"))
	assert.Equal(t, "bytes", resp.header.Get("Accept-Ranges"))
	assert.Empty(t, resp.body)
	tag, modified := resp.header.Get("ETag"), resp.header.Get("Last-Modified")
	require.NotEmpty(t, tag)
	require.NotEmpty(t, modified)

	for _, tt := range []struct {
		headers      []string
		status       int
		body         string
		contentRange string
	}{
		{[]string{"Range", "bytes=2-4"}, 206, "234", "bytes 2-4/10"},
		{[]string{"Range", "bytes=7-"}, 206, "789", "bytes 7-9/10"},
		{[]string{"Range", "bytes=-2"}, 206, "89", "bytes 8-9/10"},
		{[]string{"Range", "bytes=5-100"}, 206, "56789", "bytes 5-9/10"},
		{[]string{"Range", "bytes=10-"}, 416, "", "bytes */10"},
		{[]string{"Range", "bytes=0-1,4-5"}, 200, "0123456789", ""},
		{[]string{"Range", "lines=0-1"}, 200, "0123456789", ""},
		{[]string{"Range", "bytes=0-1", "If-Range", tag}, 206, "01", "bytes 0-1/10"},
		{[]string{"Range", "bytes=0-1", "If-Range", `"other"`}, 200, "0123456789", ""},
		{[]string{"Range", "bytes=0-1", "Accept-Encoding", "gzip, br"}, 206, "01", "bytes 0-1/10"},
		{[]string{"If-None-Match", tag}, 304, "", ""},
		{[]string{"If-None-Match", `"other"`, "If-Modified-Since", modified}, 200, "0123456789", ""},
		{[]string{"If-Modified-Since", modified}, 304, "", ""},
	} {
		resp := a.open(link, tt.headers...)
		assert.Equal(t, tt.status, resp.status, tt.headers)
		assert.Equal(t, tt.contentRange, resp.header.Get("Content-Range"), tt.headers)
		assert.Empty(t, resp.header.Get("Content-Encoding"), tt.headers)
		if tt.body != "" {
			assert.Equal(t, tt.body, resp.body, tt.headers)
		}
	}

	empty := a.uploadFile("?disk=documents", "empty.txt", "")
	resp = a.open(empty["url"].(string))
	assert.Equal(t, 200, resp.status)
	assert.Empty(t, resp.body)
}

func TestPrivateFileIsDeleted(t *testing.T) {
	for _, softDeletes := range []string{"false", "true"} {
		t.Run("soft deletes "+softDeletes, func(t *testing.T) {
			t.Setenv("DB_USE_SOFT_DELETES", softDeletes)
			a := newPrivateFilesApp(t, privateStorage)
			for _, address := range []string{"/api/file", "/api/content/file/"} {
				file := a.uploadFile("?disk=documents", "notes.txt", "Some notes")
				link := file["url"].(string)
				stored := filepath.Join(a.Disk("documents").Root(), file["path"].(string))
				require.FileExists(t, stored)
				require.Equal(t, 200, a.open(link).status)
				var body any
				if address == "/api/file" {
					body = []any{file["id"]}
				} else {
					address += file["id"].(string)
				}
				resp := a.send("DELETE", address, a.user, body)
				require.Equal(t, 200, resp.status, resp.body)
				assert.Equal(t, 404, a.open(link).status, "the link is valid, but the file is gone")
				assert.NoFileExists(t, stored)
			}

			// Only the record is in the trash, or its content is missing.
			file := a.uploadFile("?disk=documents", "notes.txt", "Some notes")
			_, err := db.Builder[*entity.Entity](a.DB(), "file").Where(db.EQ("id", file["id"])).
				Update(context.Background(), entity.New().Set("deleted_at", time.Now()))
			require.NoError(t, err)
			assert.Equal(t, 404, a.open(file["url"].(string)).status)
			file = a.uploadFile("?disk=documents", "notes.txt", "Some notes")
			require.NoError(t, a.Disk("documents").Delete(context.Background(), file["path"].(string)))
			assert.Equal(t, 404, a.open(file["url"].(string)).status)
		})
	}
}

// Root users can create records with any path.
func TestPrivateFilePathsStayOnTheDisk(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	root := a.Disk("documents").Root()
	data := filepath.Dir(root)
	require.NoError(t, os.WriteFile(filepath.Join(data, "secret.txt"), []byte("Secret"), 0600))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "directory"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "inside.txt"), []byte("Inside"), 0600))
	paths := []string{
		"../secret.txt", "directory/../../secret.txt", `..\secret.txt`, filepath.Join(data, "secret.txt"),
		"/../secret.txt", "directory", ".", "", "..", "NUL", "inside.txt/", "inside.txt\x00.png", "%2e%2e/secret.txt",
	}
	if os.Symlink(filepath.Join(data, "secret.txt"), filepath.Join(root, "link.txt")) == nil {
		paths = append(paths, "link.txt")
	} else {
		t.Log("symbolic links are not permitted here")
	}
	if os.Symlink(data, filepath.Join(root, "linked")) != nil {
		require.NoError(t, exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(root, "linked"), data).Run())
	}
	paths = append(paths, "linked/secret.txt")

	open := func(path string) apiKeyResponse {
		file := a.uploadFile("?disk=documents", "a.txt", "content")
		if _, err := db.Builder[*entity.Entity](a.DB(), "file").Where(db.EQ("id", file["id"])).
			Update(context.Background(), entity.New().Set("path", path)); err != nil {
			t.Logf("%q cannot be stored: %v", path, err)
			return apiKeyResponse{status: 404}
		}
		return a.open(file["url"].(string))
	}
	for _, path := range paths {
		resp := open(path)
		assert.Equal(t, 404, resp.status, path)
		assert.NotContains(t, resp.body, "Secret", path)
		assert.NotContains(t, resp.body, filepath.Base(filepath.Dir(data)), path)
	}
	assert.Equal(t, "Inside", open("inside.txt").body)
}

func TestPrivateFileLinksAreNotLogged(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	file := a.uploadFile("?disk=documents", "notes.txt", "Some notes")
	id, link := file["id"].(string), file["url"].(string)
	parsed, err := url.Parse(link)
	require.NoError(t, err)
	signature := parsed.Query().Get("signature")
	require.Equal(t, 200, a.open(link).status)
	require.Equal(t, 403, a.open(changeLink(t, link, "expires", "1")).status)
	require.Equal(t, 200, a.send("PUT", "/api/content/file/"+id, a.user, map[string]any{"name": "other.txt"}).status)
	require.Equal(t, 200, a.send("DELETE", "/api/content/file/"+id, a.user, nil).status)
	require.Equal(t, 404, a.open(link).status)

	require.NotEmpty(t, a.log.Messages)
	assert.NotContains(t, a.logText(), signature)
	activities, err := db.Builder[*entity.Entity](a.DB(), "_activity").Get(context.Background())
	require.NoError(t, err)
	recorded := 0
	for _, activity := range activities {
		text, err := activity.ToJSON()
		require.NoError(t, err)
		assert.NotContains(t, text, "signature=")
		if strings.Contains(text, id) {
			recorded++
		}
	}
	assert.GreaterOrEqual(t, recorded, 3)
}

func (a *privateFilesApp) logText() string {
	text := new(strings.Builder)
	for _, message := range a.log.Messages {
		text.WriteString(message.String())
		for _, param := range message.Params {
			if values, err := json.Marshal(param); err == nil {
				text.Write(values)
			}
		}
	}
	return text.String()
}
