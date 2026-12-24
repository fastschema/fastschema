package contentservice_test

import (
	"bytes"
	"context"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/rclonefs"
	rr "github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

// A deleted file must not stay available at its URL.
func TestContentServiceDeleteFileContent(t *testing.T) {
	service, guestServer := createContentService(t)
	root := t.TempDir()
	disks := utils.Must(rclonefs.NewFromConfig([]*fs.DiskConfig{{
		Name: "local_test", Driver: "local", Root: root, BaseURL: "http://localhost:3000/files",
	}}, root))
	service.Disk = func(...string) fs.Disk { return disks[0] }

	owner := utils.Must(utils.Must(service.DB().Model("user")).Create(t.Context(), entity.New().
		Set("username", "owner").Set("password", "owner").Set("provider", "local")))
	resources := fs.NewResourcesManager()
	resources.Middlewares = append(resources.Middlewares, func(c fs.Context) error {
		c.Local("user", &fs.User{ID: owner.(uuid.UUID)})
		return c.Next()
	})
	service.CreateResource(resources.Resource)
	assert.NoError(t, resources.Init())
	server := rr.NewRestfulResolver(&rr.ResolverConfig{
		ResourceManager: resources, Logger: logger.CreateMockLogger(true),
	}).Server()

	model := utils.Must(service.DB().Model("file"))
	create := func(name, path string) (uuid.UUID, string) {
		if path == "" {
			path = "uploads/" + name
			utils.Must(disks[0].Put(context.Background(), &fs.File{
				Disk: "local_test", Path: path, Name: name, Size: 4, Type: "text/plain",
				Reader: bytes.NewReader([]byte("test")),
			}))
		}
		id := utils.Must(model.Create(t.Context(), entity.New().
			Set("disk", "local_test").Set("path", path).Set("name", name).Set("type", "text/plain").Set("size", 4).Set("owner_id", owner)))
		return id.(uuid.UUID), filepath.Join(root, "uploads", name)
	}
	send := func(server *rr.Server, url string) int {
		resp := utils.Must(server.Test(httptest.NewRequest("DELETE", url, nil)))
		assert.NoError(t, resp.Body.Close())
		return resp.StatusCode
	}
	request := func(url string) int { return send(server, url) }
	count := func() int { return utils.Must(model.Query().Count(t.Context(), &db.QueryOption{})) }

	id, stored := create("one.txt", "")
	other, otherStored := create("other.txt", "")
	assert.Equal(t, 403, send(guestServer, "/content/file/"+id.String()))
	assert.FileExists(t, stored)
	assert.Equal(t, 200, request("/content/file/"+id.String()))
	assert.NoFileExists(t, stored)
	assert.FileExists(t, otherStored)

	// A file that is hosted elsewhere has only a record.
	external, _ := create("external.png", "https://cdn.example.com/external.png")
	assert.Equal(t, 200, request("/content/file/"+external.String()))
	assert.Equal(t, 1, count())

	assert.Equal(t, 200, request("/content/file/delete?filter="+url.QueryEscape(`{"name":"other.txt"}`)))
	assert.NoFileExists(t, otherStored)
	assert.Equal(t, 0, count())

	// The record is deleted even if the content is gone, and the error is reported.
	missing, stored := create("missing.txt", "")
	assert.NoError(t, os.Remove(stored))
	assert.Equal(t, 500, request("/content/file/"+missing.String()))
	assert.Equal(t, 0, count())
	assert.Equal(t, 404, request("/content/file/"+other.String()))
}
