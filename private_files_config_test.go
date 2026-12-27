package fastschema_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLinkLifetimeConfig(t *testing.T) {
	for _, tt := range []struct {
		name    string
		env     map[string]string
		seconds float64
		message string
	}{
		{"default", nil, 600, ""},
		{"variable", map[string]string{"STORAGE_LINK_LIFETIME": "60"}, 60, ""},
		{"storage", map[string]string{"STORAGE": `{"link_lifetime":30}`, "STORAGE_LINK_LIFETIME": "60"}, 30, ""},
		{"maximum", map[string]string{"STORAGE_LINK_LIFETIME": "604800"}, 604800, ""},
		{"too long", map[string]string{"STORAGE_LINK_LIFETIME": "604801"}, 0, "STORAGE_LINK_LIFETIME"},
		{"negative", map[string]string{"STORAGE": `{"link_lifetime":-1}`}, 0, "link_lifetime"},
		{"text", map[string]string{"STORAGE_LINK_LIFETIME": "10m"}, 0, "number of seconds"},
		{"private and public", map[string]string{
			"STORAGE": `{"disks":[{"name":"a","driver":"local","root":"a","private":true,"public_path":"/files"}]}`,
		}, 0, "public_path"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("STORAGE_LINK_LIFETIME", "")
			app, err := newEnvApp(t, tt.env)
			if tt.message != "" {
				require.ErrorContains(t, err, tt.message)
				return
			}
			require.NoError(t, err)
			assert.InDelta(t, tt.seconds, app.Config().StorageConfig.GetLinkLifetime().Seconds(), 0)
		})
	}
}

func TestFileURL(t *testing.T) {
	clearEnvs(t)
	app, err := fastschema.New(&fs.Config{
		Dir: t.TempDir(), HideResourcesInfo: true, BaseURL: "https://app.example.com/",
		StorageConfig: &fs.StorageConfig{Disks: []*fs.DiskConfig{
			{Name: "public", Driver: "local", Root: "./public", PublicPath: "/files", BaseURL: "https://app.example.com/files"},
			{Name: "documents", Driver: "local", Root: "./documents", Private: true},
		}},
	})
	require.NoError(t, err)
	shutdownAfter(t, app)

	id := uuid.New()
	for _, tt := range []struct {
		file *fs.File
		want string
	}{
		{&fs.File{Disk: "public", Path: "a.txt"}, "https://app.example.com/files/a.txt"},
		{&fs.File{Path: "https://cdn.example.com/a.txt"}, "https://cdn.example.com/a.txt"},
		{&fs.File{ID: id, Disk: "documents", Path: "a.txt"}, "https://app.example.com/api/file/content/" + id.String() + "?expires="},
		{&fs.File{Disk: "documents", Path: "a.txt"}, ""},
		{&fs.File{ID: id, Disk: "missing", Path: "a.txt"}, ""},
		{&fs.File{ID: id, Disk: "documents"}, ""},
		{nil, ""},
	} {
		link, err := app.FileURL(tt.file, false)
		if tt.want == "" {
			require.Error(t, err)
			assert.Empty(t, link)
			continue
		}
		require.NoError(t, err)
		assert.Contains(t, link, tt.want)
	}
	assert.Empty(t, app.Disk("documents").URL("a.txt"))
}

func TestPrivateFilesInOpenAPI(t *testing.T) {
	clearEnvs(t)
	app, err := fastschema.New(&fs.Config{Dir: t.TempDir(), HideResourcesInfo: true})
	require.NoError(t, err)
	shutdownAfter(t, app)
	spec, err := app.CreateOpenAPISpec()
	require.NoError(t, err)

	type operation struct {
		Parameters []struct {
			Name, In string
			Required bool
		}
		Responses map[string]struct{ Content map[string]any }
	}
	document := struct {
		Paths map[string]map[string]json.RawMessage
	}{}
	require.NoError(t, json.Unmarshal(spec, &document))

	find := func(path, method string) (found operation) {
		require.NoError(t, json.Unmarshal(document.Paths[path][method], &found), path)
		return found
	}

	upload := find("/api/file/upload", "post")
	require.Len(t, upload.Parameters, 1)
	assert.Equal(t, "disk", upload.Parameters[0].Name)
	assert.Equal(t, "query", upload.Parameters[0].In)
	assert.False(t, upload.Parameters[0].Required)

	content := find("/api/file/content/{id}", "get")
	required := map[string]bool{}
	for _, parameter := range content.Parameters {
		required[parameter.Name] = parameter.Required
	}
	assert.Equal(t, map[string]bool{"id": true, "expires": true, "signature": true, "download": false}, required)
	assert.Contains(t, content.Responses["200"].Content, "application/octet-stream")
	assert.Contains(t, find("/api/file/disks", "get").Responses, "200")
}

// Apps without a private disk have the new routes, but they give nothing.
func TestWithoutPrivateDisks(t *testing.T) {
	a := newAPIKeyApp(t)
	resp := a.send(http.MethodGet, "/api/file/disks", a.user, nil)
	require.Equal(t, 200, resp.status, resp.body)
	assert.JSONEq(t, `{"data":{"private":[],"default_private":false,"default_allowed":true}}`, resp.body)
	resp = a.upload("/api/file/upload", a.user, "a.txt")
	require.Equal(t, 200, resp.status, resp.body)
	link := resp.text("success", 0, "url")
	assert.Equal(t, "http://localhost:8000/files/"+resp.text("success", 0, "path"), link)

	req := httptest.NewRequest(http.MethodGet, "/api/file/content/"+resp.text("success", 0, "id")+"?expires=9999999999&signature=x", nil)
	assert.Equal(t, 403, a.do(req).status)
}
