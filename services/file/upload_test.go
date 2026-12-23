package file_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
)

func createTestImage(t *testing.T) string {
	tmpFilePath := t.TempDir() + "/image.png"
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))

	c := color.RGBA{255, 255, 255, 255}
	for y := 0; y < img.Bounds().Dy(); y++ {
		for x := 0; x < img.Bounds().Dx(); x++ {
			img.Set(x, y, c)
		}
	}

	f, err := os.Create(tmpFilePath)
	assert.NoError(t, err)
	defer f.Close()

	assert.NoError(t, png.Encode(f, img))
	return tmpFilePath
}

type uploadResponse struct {
	Data map[string][]*fs.File `json:"data"`
}

func createFileBody(t *testing.T) (*multipart.Writer, *bytes.Buffer) {
	filePath := createTestImage(t)
	body := new(bytes.Buffer)
	mw := multipart.NewWriter(body)
	file, err := os.Open(filePath)
	assert.NoError(t, err)
	defer func() { assert.NoError(t, file.Close()) }()

	w, err := mw.CreateFormFile("field", filePath)
	assert.NoError(t, err)
	_, err = io.Copy(w, file)
	assert.NoError(t, err)
	return mw, body
}

func TestFileServiceUpload(t *testing.T) {
	ms, server := createFileService(t)

	// Case 1: Error due to contraint violation
	mw, body := createFileBody(t)
	mw.Close()
	req := httptest.NewRequest("POST", "/file/upload", body)
	req.Header.Add("Content-Type", mw.FormDataContentType())
	resp := utils.Must(server.Test(req))
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 200, resp.StatusCode)

	fileUploadResponse := uploadResponse{}
	response := utils.Must(utils.ReadCloserToString(resp.Body))
	assert.NoError(t, json.Unmarshal([]byte(response), &fileUploadResponse))
	assert.Len(t, fileUploadResponse.Data["error"], 1)
	assert.Contains(t, response, `"error":"The file could not be saved"`)
	assert.Empty(t, storedFiles(t, ms.Disk().Root()), "nothing refers to the file")

	// Case 2: Error due to invalid file
	userModel := utils.Must(ms.DB().Model("user"))
	// Create user with the same UUID that the middleware uses
	assert.True(t, utils.Must(userModel.CreateFromJSON(context.Background(), `{"id": "00000000-0000-0000-0000-000000000001", "username": "test", "password": "123", "provider": "local"}`)) != nil)

	req = httptest.NewRequest("POST", "/file/upload", body)
	req.Header.Add("Content-Type", mw.FormDataContentType())
	resp = utils.Must(server.Test(req))
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 500, resp.StatusCode)

	// Case 3: Success
	mw, body = createFileBody(t)
	mw.Close()
	req = httptest.NewRequest("POST", "/file/upload", body)
	req.Header.Add("Content-Type", mw.FormDataContentType())
	resp = utils.Must(server.Test(req))
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 200, resp.StatusCode)
	response = utils.Must(utils.ReadCloserToString(resp.Body))
	assert.NoError(t, json.Unmarshal([]byte(response), &fileUploadResponse))
	assert.Len(t, fileUploadResponse.Data["success"], 1)
	assert.Len(t, storedFiles(t, ms.Disk().Root()), 1)
}

func storedFiles(t *testing.T, root string) (files []string) {
	t.Helper()
	assert.NoError(t, filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			files = append(files, path)
		}
		return err
	}))
	return files
}

func TestFileServiceUploadSmallFiles(t *testing.T) {
	ms, server := createFileService(t)
	utils.Must(utils.Must(ms.DB().Model("user")).CreateFromJSON(t.Context(),
		`{"id": "00000000-0000-0000-0000-000000000001", "username": "test", "password": "test", "provider": "local"}`,
	))
	body := new(bytes.Buffer)
	mw := multipart.NewWriter(body)
	utils.Must(mw.CreateFormFile("a", "empty.txt"))
	_, err := io.WriteString(utils.Must(mw.CreateFormFile("b", "notes.txt")), "Some notes")
	assert.NoError(t, err)
	assert.NoError(t, mw.Close())

	upload := func(user string) *http.Response {
		req := httptest.NewRequest("POST", "/file/upload", bytes.NewReader(body.Bytes()))
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("X-Test-User", user)
		return utils.Must(server.Test(req, -1))
	}

	resp := upload("")
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 200, resp.StatusCode)
	var result uploadResponse
	assert.NoError(t, json.NewDecoder(resp.Body).Decode(&result))
	assert.Empty(t, result.Data["error"])
	if files := result.Data["success"]; assert.Len(t, files, 2) {
		assert.Equal(t, "empty.txt", files[0].Name)
		assert.Equal(t, uint64(0), files[0].Size)
		assert.Equal(t, "notes.txt", files[1].Name)
		assert.Equal(t, uint64(10), files[1].Size)
		assert.Equal(t, "text/plain; charset=utf-8", files[1].Type)
	}

	// Guests can have the permission to upload files, but they are no users.
	guestResp := upload("guest")
	defer func() { assert.NoError(t, guestResp.Body.Close()) }()
	assert.Equal(t, 401, guestResp.StatusCode)
	assert.Len(t, storedFiles(t, ms.Disk().Root()), 2)
}

// Browsers run the scripts of these files on the origin of the dashboard.
func TestFileServiceUploadActiveContent(t *testing.T) {
	ms, server := createFileService(t)
	utils.Must(utils.Must(ms.DB().Model("user")).CreateFromJSON(t.Context(),
		`{"id": "00000000-0000-0000-0000-000000000001", "username": "test", "password": "test", "provider": "local"}`,
	))
	svg := `<svg xmlns="http://www.w3.org/2000/svg"><script>1</script></svg>`
	for _, tt := range []struct {
		name, content string
		allowed       bool
	}{
		{"page.html", "<html><script>1</script></html>", false},
		{"page.HTM", "text", false},
		{"page.xhtml", "text", false},
		{"page.mhtml", "text", false},
		{"image.svg", svg, false},
		{"image.svgz", "text", false},
		{"page.txt", "<!DOCTYPE html><script>1</script>", false},
		{"page", "<script>1</script>", false},
		{"image.png", svg, false},
		{"image", `<?xml version="1.0"?><!-- c --><!DOCTYPE svg>` + "\n" + svg, false},
		{"notes.txt", "A note about <svg> and <html>", true},
		{"feed.xml", `<?xml version="1.0"?><feed></feed>`, true},
		{"data.zip", "PK\x03\x04", true},
	} {
		body := new(bytes.Buffer)
		mw := multipart.NewWriter(body)
		_, err := io.WriteString(utils.Must(mw.CreateFormFile("file", tt.name)), tt.content)
		assert.NoError(t, err)
		assert.NoError(t, mw.Close())
		req := httptest.NewRequest("POST", "/file/upload", body)
		req.Header.Add("Content-Type", mw.FormDataContentType())
		resp := utils.Must(server.Test(req))
		var result uploadResponse
		assert.NoError(t, json.NewDecoder(resp.Body).Decode(&result))
		assert.NoError(t, resp.Body.Close())
		assert.Len(t, result.Data["success"], utils.If(tt.allowed, 1, 0), tt.name)
		assert.Len(t, result.Data["error"], utils.If(tt.allowed, 0, 1), tt.name)
		for _, file := range result.Data["error"] {
			assert.Equal(t, "Files of this type are not allowed", file.Error, tt.name)
		}
	}
}
