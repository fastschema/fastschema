package plugins_test

import (
	"context"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const filesPlugin = `
const link = (id, options) => options ? $files().URL(id, options) : $files().URL(id);
const linkOfRecord = () => $files().URL($db().Builder('file').First($context()).Get('id'), { download: true });
const urlOfRecord = () => String($db().Builder('file').First($context()).Get('url') ?? '');
export default { link, linkOfRecord, urlOfRecord };
`

func TestPluginLinksToPrivateFiles(t *testing.T) {
	app, plugin := newAccessPlugin(t, &fs.Config{
		BaseURL: "http://localhost:8000",
		StorageConfig: &fs.StorageConfig{Disks: []*fs.DiskConfig{
			{Name: "documents", Driver: "local", Root: "./documents", Private: true},
		}},
	}, filesPlugin)
	ctx := context.Background()
	user, err := db.Create[*fs.User](ctx, app.DB(), fs.Map{"username": "user", "provider": "local"})
	require.NoError(t, err)
	stored, err := app.Disk().PutReader(ctx, strings.NewReader("Some notes"), 10, "text/plain", "notes.txt")
	require.NoError(t, err)
	file, err := db.Create[*fs.File](ctx, app.DB(), fs.Map{
		"disk": "documents", "name": "notes.txt", "path": stored.Path, "type": "text/plain", "size": 10, "owner_id": user.ID,
	})
	require.NoError(t, err)
	handler, err := app.HTTPAdaptor()
	require.NoError(t, err)

	open := func(link any) *httptest.ResponseRecorder {
		parsed, err := url.Parse(link.(string))
		require.NoError(t, err)
		resp := httptest.NewRecorder()
		handler(resp, httptest.NewRequest("GET", parsed.RequestURI(), nil))
		return resp
	}

	link, err := plugin.InvokeJsFunc("link", file.ID.String())
	require.NoError(t, err)
	resp := open(link)
	assert.Equal(t, "Some notes", resp.Body.String())
	assert.True(t, strings.HasPrefix(resp.Header().Get("Content-Disposition"), "inline"))

	link, err = plugin.InvokeJsFunc("linkOfRecord")
	require.NoError(t, err)
	resp = open(link)
	assert.Equal(t, "Some notes", resp.Body.String())
	assert.True(t, strings.HasPrefix(resp.Header().Get("Content-Disposition"), "attachment"))
	assert.Equal(t, 403, open(strings.Replace(link.(string), "&download=1", "", 1)).Code)

	// A plugin that only reads records gets no link that it could store by mistake.
	link, err = plugin.InvokeJsFunc("urlOfRecord")
	require.NoError(t, err)
	assert.Empty(t, link)

	_, err = plugin.InvokeJsFunc("link", file.ID.String(), map[string]any{"lifetime": 5})
	require.ErrorContains(t, err, "download")
	_, err = plugin.InvokeJsFunc("link", "0198c0de-0000-7000-8000-000000000000")
	require.Error(t, err)
}

func TestPluginThumbnails(t *testing.T) {
	storage := &fs.StorageConfig{
		Disks:      []*fs.DiskConfig{{Name: "public", Driver: "local", Root: "./public"}},
		Thumbnails: &fs.ThumbnailsConfig{Sizes: map[string]*fs.ThumbnailSize{"small": {Width: 10}}},
	}
	app, plugin := newAccessPlugin(t, &fs.Config{BaseURL: "http://localhost:8000", StorageConfig: storage}, `
		const thumbnail = (id, size) => $files().Thumbnail(id, size);
		export default { thumbnail };
	`)
	ctx := context.Background()
	user, err := db.Create[*fs.User](ctx, app.DB(), fs.Map{"username": "user", "provider": "local"})
	require.NoError(t, err)
	create := func(contentType string) string {
		file, err := db.Create[*fs.File](ctx, app.DB(), fs.Map{
			"disk": "public", "name": "a", "path": "a", "type": contentType, "size": 10, "owner_id": user.ID,
		})
		require.NoError(t, err)
		return file.ID.String()
	}

	id := create("image/png")
	link, err := plugin.InvokeJsFunc("thumbnail", id, "small")
	require.NoError(t, err)
	assert.Contains(t, link, "http://localhost:8000/api/file/thumbnail/"+id+"/small?")
	_, err = plugin.InvokeJsFunc("thumbnail", id, "large")
	require.ErrorContains(t, err, "large")
	_, err = plugin.InvokeJsFunc("thumbnail", create("text/plain"), "small")
	require.ErrorContains(t, err, "image")
	_, err = plugin.InvokeJsFunc("thumbnail", "0198c0de-0000-7000-8000-000000000000", "small")
	require.Error(t, err)
}
