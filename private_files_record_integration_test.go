package fastschema_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A link is for a record. Whoever knows the path of a file must not get a link by writing
// the path into a record of their own.
func TestPrivateFilePathInOtherRecord(t *testing.T) {
	a := newPrivateFilesApp(t, privateStorage)
	resp := a.uploadContent("?disk=documents", a.root, "secret.txt", "Secret", nil)
	require.Equal(t, 200, resp.status, resp.body)
	path := resp.text("success", 0, "path")
	own := a.uploadFile("?disk=documents", "own.txt", "Own")["id"].(string)
	public := a.uploadFile("", "public.txt", "Public")["id"].(string)

	stored := map[string]any{"disk": "documents", "path": path}
	column := map[string]any{"disk": "'documents'", "path": "'" + path + "'"}
	with := func(changes map[string]any) map[string]any {
		data := map[string]any{"name": "x.txt", "type": "text/plain", "size": 6, "disk": "documents", "path": "https://example.com/x.txt"}
		for name, value := range changes {
			data[name] = value
		}
		return data
	}

	requests := []struct {
		method, path string
		data         any
	}{
		{"POST", "/api/content/file", with(stored)},
		{"POST", "/api/content/file", with(map[string]any{"$set": stored})},
		{"POST", "/api/content/file", with(map[string]any{"$expr": column})},
	}
	for _, id := range []string{own, public} {
		for _, data := range []any{
			stored, map[string]any{"path": path}, map[string]any{"$set": stored}, map[string]any{"$expr": column},
			map[string]any{"$add": stored}, map[string]any{"name": "y.txt", "$expr": map[string]any{"path": "'" + path + "'"}},
		} {
			requests = append(requests, []struct {
				method, path string
				data         any
			}{
				{"PUT", "/api/content/file/" + id, data},
				{"PUT", fmt.Sprintf(`/api/content/file/update?filter={"id":"%s"}`, id), data},
			}...)
		}
	}
	for _, request := range requests {
		resp := a.send(request.method, request.path, a.user, request.data)
		assert.Contains(t, []int{400, 403}, resp.status, "%s %v: %s", request.method, request.data, resp.body)
	}

	resp = a.send("GET", "/api/content/file?limit=100", a.user, nil)
	require.Equal(t, 200, resp.status, resp.body)
	records, _ := resp.get("items").([]any)
	require.NotEmpty(t, records)
	secrets := 0
	for _, record := range records {
		link, _ := record.(map[string]any)["url"].(string)
		if link != "" && a.open(link).body == "Secret" {
			secrets++
		}
	}
	assert.Equal(t, 1, secrets, "only the record of the file itself")
}
