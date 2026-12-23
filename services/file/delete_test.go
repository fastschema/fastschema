package file_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
)

func TestFileServiceDeleteErrorNotFound(t *testing.T) {
	ms, server := createFileService(t)
	userModel := utils.Must(ms.DB().Model("user"))
	userID := utils.Must(userModel.CreateFromJSON(context.Background(), `{
		"id": "00000000-0000-0000-0000-000000000001",
		"username": "test",
		"password": "test",
		"provider": "local"
	}`))

	fileModel := utils.Must(ms.DB().Model("file"))
	fileID := utils.Must(fileModel.CreateFromJSON(context.Background(), fmt.Sprintf(`{
		"disk": "local_test",
		"path": "some/path/test.txt",
		"name": "test.txt",
		"size": 1,
		"type": "text/plain",
		"owner_id": "%v"
	}`, userID)))

	// Case 1: success
	req := httptest.NewRequest("DELETE", "/file", bytes.NewReader([]byte(fmt.Sprintf(`["%v"]`, fileID))))
	resp := utils.Must(server.Test(req))
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 500, resp.StatusCode)
}

func TestFileServiceDelete(t *testing.T) {
	ms, server := createFileService(t)
	userModel := utils.Must(ms.DB().Model("user"))
	userID := utils.Must(userModel.CreateFromJSON(context.Background(), `{
		"id": "00000000-0000-0000-0000-000000000001",
		"username": "test",
		"password": "test",
		"provider": "local"
	}`))
	fileModel := utils.Must(ms.DB().Model("file"))
	fileID := utils.Must(fileModel.CreateFromJSON(context.Background(), fmt.Sprintf(`{
		"disk": "local_test",
		"path": "some/path/test.txt",
		"name": "test.txt",
		"size": 1,
		"type": "text/plain",
		"owner_id": "%v"
	}`, userID)))

	testFile := &fs.File{
		Disk:   "local_test",
		Path:   "some/path/test.txt",
		Name:   "test.txt",
		Size:   4,
		Type:   "text/plain",
		Reader: bytes.NewReader([]byte("test")),
	}

	result := utils.Must(ms.Disk().Put(context.Background(), testFile))
	assert.Equal(t, "http://localhost:3000/files/some/path/test.txt", result.URL)

	// Case 1: success
	req := httptest.NewRequest("DELETE", "/file", bytes.NewReader([]byte(fmt.Sprintf(`["%v"]`, fileID))))
	resp := utils.Must(server.Test(req))
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 200, resp.StatusCode)
}

// A record referencing an external URL owns no storage object; deleting it must
// remove only the row and skip disk.Delete (which would otherwise fail).
func TestFileServiceDeleteURLRecord(t *testing.T) {
	ms, server := createFileService(t)
	userModel := utils.Must(ms.DB().Model("user"))
	userID := utils.Must(userModel.CreateFromJSON(context.Background(), `{
		"id": "00000000-0000-0000-0000-000000000001",
		"username": "test",
		"password": "test",
		"provider": "local"
	}`))
	fileModel := utils.Must(ms.DB().Model("file"))
	fileID := utils.Must(fileModel.CreateFromJSON(context.Background(), fmt.Sprintf(`{
		"disk": "",
		"path": "https://cdn.example.com/img.png",
		"name": "img.png",
		"size": 1,
		"type": "image/png",
		"owner_id": "%v"
	}`, userID)))

	req := httptest.NewRequest("DELETE", "/file", bytes.NewReader([]byte(fmt.Sprintf(`["%v"]`, fileID))))
	resp := utils.Must(server.Test(req))
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 200, resp.StatusCode)
}

// An object that cannot be deleted must not keep the objects of the other files.
func TestFileServiceDeleteContinuesAfterError(t *testing.T) {
	ms, server := createFileService(t)
	userID := utils.Must(utils.Must(ms.DB().Model("user")).CreateFromJSON(t.Context(),
		`{"id": "00000000-0000-0000-0000-000000000001", "username": "test", "password": "test", "provider": "local"}`,
	))
	fileModel := utils.Must(ms.DB().Model("file"))
	ids := []any{}
	for _, name := range []string{"a.txt", "missing.txt", "z.txt"} {
		ids = append(ids, utils.Must(fileModel.CreateFromJSON(t.Context(), fmt.Sprintf(
			`{"disk": "local_test", "path": %q, "name": %q, "size": 4, "type": "text/plain", "owner_id": "%v"}`, name, name, userID,
		))))
		if name != "missing.txt" {
			utils.Must(ms.Disk().PutReader(t.Context(), strings.NewReader("test"), 4, "text/plain", name))
		}
	}

	resp := utils.Must(server.Test(httptest.NewRequest("DELETE", "/file", bytes.NewReader(utils.Must(json.Marshal(ids)))), -1))
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 500, resp.StatusCode)
	assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), "1 of 3 files")
	assert.Empty(t, storedFiles(t, ms.Disk().Root()))
	assert.Equal(t, 0, utils.Must(fileModel.Query().Count(t.Context(), &db.QueryOption{})))
}

func TestFileServiceDeleteOfOtherUsers(t *testing.T) {
	ms, server := createFileService(t)
	userModel := utils.Must(ms.DB().Model("user"))
	fileModel := utils.Must(ms.DB().Model("file"))
	files := map[string]any{}
	for user, id := range map[string]string{
		"requester": "00000000-0000-0000-0000-000000000001",
		"other":     "00000000-0000-0000-0000-000000000002",
	} {
		_, err := userModel.CreateFromJSON(t.Context(), fmt.Sprintf(
			`{"id": %q, "username": %q, "password": "test", "provider": "local"}`, id, user,
		))
		assert.NoError(t, err)
		files[user] = utils.Must(fileModel.CreateFromJSON(t.Context(), fmt.Sprintf(`{
			"disk": "", "path": "https://cdn.example.com/%s.png", "name": "img.png", "size": 1, "type": "image/png", "owner_id": %q
		}`, user, id)))
	}
	remove := func(header string, ids ...any) int {
		req := httptest.NewRequest("DELETE", "/file", bytes.NewReader(utils.Must(json.Marshal(ids))))
		req.Header.Set("X-Test-User", header)
		resp := utils.Must(server.Test(req))
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		return resp.StatusCode
	}
	count := func() int { return utils.Must(fileModel.Query().Count(t.Context(), &db.QueryOption{})) }

	assert.Equal(t, 403, remove("", files["other"]))
	assert.Equal(t, 403, remove("guest", files["other"]))
	assert.Equal(t, 403, remove("", files["requester"], files["other"]), "all or nothing")
	assert.Equal(t, 2, count())
	assert.Equal(t, 200, remove("", files["requester"]))
	assert.Equal(t, 200, remove("root", files["other"]), "root users can delete every file")
	assert.Equal(t, 0, count())
}
