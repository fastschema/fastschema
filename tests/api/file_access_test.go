package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

// The content API has the same limits for files as the file service.
func TestContentFileAccess(t *testing.T) {
	app := CreateTestApp(t)
	app.authService.Roles = func() []*fs.Role {
		return []*fs.Role{
			{ID: app.adminRoleID, Name: fs.RoleAdmin.Name, Root: true},
			{ID: app.userRoleID, Name: fs.RoleUser.Name, Permissions: []*fs.Permission{
				{Resource: "api.content.*", Value: "allow"},
			}},
		}
	}

	type object = map[string]any
	ctx := t.Context()
	create := func(name string, owner uuid.UUID) uuid.UUID {
		return utils.Must(db.Builder[*fs.File](app.db).Create(ctx, entity.New().
			Set("disk", "public").Set("name", name).Set("path", name).Set("type", "text/plain").
			Set("size", 1).Set("owner_id", owner))).ID
	}
	send := func(method, path, token string, body object) int {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(utils.Must(json.Marshal(body)))
		}
		req := httptest.NewRequest(method, "/api/content/"+path, reader)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, _ := app.doRequest(req)
		return resp.Code
	}
	state := func() string {
		files := utils.Must(db.Builder[*fs.File](app.db).Select("id", "disk", "name", "path", "owner_id").Order("id").Get(ctx))
		return string(utils.Must(json.Marshal(files)))
	}
	filter := func(value string) string { return "?filter=" + url.QueryEscape(value) }

	other, second, own := create("other.txt", app.adminUser.ID), create("second.txt", app.adminUser.ID), create("own.txt", app.normalUser.ID)
	otherPath, ownPath := fmt.Sprintf("file/%v", other), fmt.Sprintf("file/%v", own)
	self := fmt.Sprintf("user/%v", app.normalUser.ID)
	ownID, otherFile := app.normalUser.ID, []object{{"id": other}}

	before := state()
	for _, tt := range []struct {
		name, method, path string
		body               object
	}{
		{"delete", "DELETE", otherPath, nil},
		{"bulk delete", "DELETE", "file/delete" + filter(`{"name":"other.txt"}`), nil},
		{"bulk delete with own files", "DELETE", "file/delete" + filter(`{"type":"text/plain"}`), nil},
		{"take over with owner_id", "PUT", otherPath, object{"owner_id": ownID}},
		{"take over with owner", "PUT", otherPath, object{"owner": object{"id": ownID}}},
		{"take over with $set", "PUT", otherPath, object{"$set": object{"owner_id": ownID}}},
		{"take over with $clear", "PUT", otherPath, object{"$clear": object{"owner": true}}},
		{"bulk take over", "PUT", "file/update" + filter(`{"name":"other.txt"}`), object{"owner_id": ownID}},
		{"take over with the own account", "PUT", self, object{"files": otherFile}},
		{"take over with $add in the own account", "PUT", self, object{"$add": object{"files": otherFile}}},
		{"take over with a new user", "POST", "user", object{"username": "new", "provider": "local", "files": otherFile}},
		{"path of an own file", "PUT", ownPath, object{"path": "other.txt"}},
		{"path of an own file in $set", "PUT", ownPath, object{"$set": object{"path": "other.txt"}}},
		{"disk of an own file", "PUT", ownPath, object{"disk": "private"}},
		{"new record for a stored file", "POST", "file", object{
			"disk": "public", "name": "copy", "path": "other.txt", "type": "text/plain", "size": 1, "owner_id": ownID,
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, 403, send(tt.method, tt.path, app.normalToken, tt.body))
			after := state()
			assert.True(t, before == after, "the files have changed: %s", after)
			before = after
		})
	}

	external := object{
		"disk": "public", "name": "external", "path": "https://example.com/a.png", "type": "image/png", "size": 1,
		"owner_id": ownID,
	}
	for _, tt := range []struct {
		name, method, path, token string
		body                      object
	}{
		{"rename a file", "PUT", otherPath, app.normalToken, object{"name": "renamed.txt"}},
		{"add an external file", "POST", "file", app.normalToken, external},
		{"delete an own file", "DELETE", ownPath, app.normalToken, nil},
		{"root changes the owner", "PUT", otherPath, app.adminToken, object{"owner_id": ownID}},
		{"root changes the path", "PUT", otherPath, app.adminToken, object{"path": "moved.txt"}},
		{"bulk delete of own files", "DELETE", "file/delete" + filter(`{"path":"moved.txt"}`), app.normalToken, nil},
		{"root deletes any file", "DELETE", fmt.Sprintf("file/%v", second), app.adminToken, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, 200, send(tt.method, tt.path, tt.token, tt.body))
		})
	}
	assert.Equal(t, 1, utils.Must(db.Builder[*fs.File](app.db).Count(ctx)), "only the external file is left")
}
