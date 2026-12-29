package restfulresolver_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
)

func TestMethodNotAllowed(t *testing.T) {
	filesDir, dashDir := tempDir(t), tempDir(t)
	utils.WriteFile(filesDir+"/photo.txt", "photo")
	utils.WriteFile(dashDir+"/index.html", "<html></html>")

	const notAllowed = `{"error":{"code":"405","message":"Method Not Allowed"}}`
	notFound := func(target string) string {
		return `{"error":{"code":"404","message":"Cannot ` + target + `"}}`
	}
	for _, filesPath := range []string{"/files", "/"} {
		handler := func(fs.Context, any) (string, error) { return "ok", nil }
		resources := fs.NewResourcesManager()
		resources.Middlewares = append(resources.Middlewares, func(c fs.Context) error { return c.Next() })
		resources.Group("api").
			Add(fs.Get("brand", handler)).
			Add(fs.Post("login", handler)).
			Add(fs.NewResource("detail", handler, &fs.Meta{Get: "/item/:id"})).
			Add(fs.NewResource("update", handler, &fs.Meta{Put: "/item/:id"}))
		log := logger.CreateMockLogger(true)
		server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
			ResourceManager: resources,
			Logger:          log,
			StaticFSs: []*fs.StaticFs{
				{BasePath: filesPath, RootDir: filesDir},
				{BasePath: "/dash", RootFS: http.Dir(dashDir), NotFoundFile: "index.html"},
			},
			Ready: func() bool { return true },
		}).Server()

		for _, test := range []struct {
			method, path string
			status       int
			allow, body  string
		}{
			{"POST", "/api/brand", 405, "GET, HEAD", notAllowed},
			{"POST", "/api/brand/", 405, "GET, HEAD", notAllowed},
			{"GET", "/api/login", 405, "POST", notAllowed},
			{"HEAD", "/api/login", 405, "POST", ""},
			{"DELETE", "/api/item/5", 405, "GET, HEAD, PUT", notAllowed},
			{"TRACE", "/api/item/5", 405, "GET, HEAD, PUT", notAllowed},
			{"GET", "/api/brand", 200, "", `{"data":"ok"}`},
			{"HEAD", "/api/brand", 200, "", ""},
			{"OPTIONS", "/api/brand", 200, "", ""},
			{"OPTIONS", "/api/nothing", 200, "", ""},
			{"POST", "/api/nothing", 404, "", notFound("POST /api/nothing")},
			{"GET", "/api/nothing", 404, "", notFound("GET /api/nothing")},
			{"POST", "/files/photo.txt", 404, "", notFound("POST /files/photo.txt")},
			{"POST", "/dash/", 404, "", notFound("POST /dash/")},
			{"POST", "/health/live", 404, "", notFound("POST /health/live")},
		} {
			for _, origin := range []string{"", "https://example.com"} {
				request := httptest.NewRequest(test.method, test.path, nil)
				if origin != "" {
					request.Header.Set("Origin", origin)
					request.Header.Set("Access-Control-Request-Method", "POST")
				}
				name := test.method + " " + test.path + ", files at " + filesPath + ", origin " + origin
				resp := utils.Must(server.Test(request))
				assert.Equal(t, test.status, resp.StatusCode, name)
				assert.Equal(t, test.allow, resp.Header.Get("Allow"), name)
				assert.Equal(t, test.body, utils.Must(utils.ReadCloserToString(resp.Body)), name)
				assert.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"), name)
			}
		}

		for _, message := range log.All() {
			assert.Equal(t, "Info", message.Type, message.String())
		}
	}
}
