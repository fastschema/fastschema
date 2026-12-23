package fastschema_test

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The URL in the response of an upload must lead to the uploaded file.
func TestUploadedFileIsServedAtItsURL(t *testing.T) {
	for _, tt := range []struct {
		name  string
		disks []*fs.DiskConfig
	}{
		{"default disk", nil},
		{"base URL with the public path", []*fs.DiskConfig{{
			Name: "public", Driver: "local", Root: "./public", PublicPath: "/files", BaseURL: "http://localhost:8000/files",
		}}},
		{"base URL without the public path", []*fs.DiskConfig{{
			Name: "public", Driver: "local", Root: "./public", PublicPath: "/files", BaseURL: "http://localhost:8000",
		}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clearEnvs(t)
			config := &fs.Config{
				Dir: tempDir(t), HideResourcesInfo: true, BaseURL: "http://localhost:8000", Logger: logger.CreateMockLogger(true),
			}
			if tt.disks != nil {
				config.StorageConfig = &fs.StorageConfig{DefaultDisk: "public", Disks: tt.disks}
			}
			app, err := fastschema.New(config)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, app.Shutdown()) })
			app.API().Add(fs.Post("test-upload", func(c fs.Context, _ any) (*fs.File, error) {
				files, err := c.Files()
				if err != nil {
					return nil, err
				}
				return app.Disk().Put(c, files[0])
			}, &fs.Meta{Public: true}))
			handler, err := app.HTTPAdaptor()
			require.NoError(t, err)

			body := new(bytes.Buffer)
			form := multipart.NewWriter(body)
			part, err := form.CreateFormFile("file", "notes.txt")
			require.NoError(t, err)
			_, err = io.WriteString(part, "Some notes")
			require.NoError(t, err)
			require.NoError(t, form.Close())
			req := httptest.NewRequest(http.MethodPost, "/api/test-upload", body)
			req.Header.Set("Content-Type", form.FormDataContentType())
			resp := httptest.NewRecorder()
			handler(resp, req)
			require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			var result struct{ Data fs.File }
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &result))

			fileURL, err := url.Parse(result.Data.URL)
			require.NoError(t, err)
			resp = httptest.NewRecorder()
			handler(resp, httptest.NewRequest(http.MethodGet, fileURL.Path, nil))
			assert.Equal(t, http.StatusOK, resp.Code, result.Data.URL)
			assert.Equal(t, "Some notes", resp.Body.String())
		})
	}
}

// tempDir is t.TempDir, but it does not fail if the server still has open files,
// which cannot be removed on Windows.
func tempDir(t *testing.T) string {
	dir, err := os.MkdirTemp("", "fastschema")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
