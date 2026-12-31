package restfulresolver_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	bodyOK          = `{"status":"ok"}`
	bodyUnavailable = `{"status":"unavailable"}`
)

type healthTest struct {
	t        *testing.T
	resolver *restfulresolver.RestfulResolver
	log      *logger.MockLogger
}

// newHealthTest creates a server that is not ready.
func newHealthTest(
	t *testing.T, resources *fs.ResourcesManager, statics ...*fs.StaticFs,
) *healthTest {
	t.Helper()
	require.NoError(t, resources.Init())
	log := logger.CreateMockLogger(true)
	return &healthTest{t: t, log: log, resolver: restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources,
		Logger:          log,
		StaticFSs:       statics,
		Ready:           func() bool { return false },
	})}
}

func (h *healthTest) request(method, path string, headers ...string) (*http.Response, string) {
	h.t.Helper()
	req := httptest.NewRequest(method, path, nil)
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := h.resolver.Server().Test(req)
	require.NoError(h.t, err)
	defer closeResponse(h.t, resp)
	return resp, utils.Must(utils.ReadCloserToString(resp.Body))
}

func (h *healthTest) expect(method, path string, status int, body string) {
	h.t.Helper()
	resp, got := h.request(method, path)
	assert.Equal(h.t, status, resp.StatusCode, "%s %s", method, path)
	assert.Equal(h.t, body, got, "%s %s", method, path)
}

func TestHealth(t *testing.T) {
	// A static mount that misses leaves a status behind.
	h := newHealthTest(t, fs.NewResourcesManager(),
		&fs.StaticFs{BasePath: "/", RootDir: tempDir(t)},
		&fs.StaticFs{BasePath: "/", RootFS: http.Dir(tempDir(t))},
	)

	h.expect("GET", "/health/live", 200, bodyOK)
	h.expect("GET", "/health/ready", 503, bodyUnavailable)
	h.expect("HEAD", "/health/live", 200, "")
	h.expect("HEAD", "/health/ready", 503, "")
	h.expect("GET", "/health/live/", 200, bodyOK)

	resp, _ := h.request("GET", "/health/ready")
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	assert.Equal(t, "application/json", resp.Header.Get("Content-Type"))
	assert.Empty(t, h.log.Messages, "probes must not fill the request log")

	for _, path := range []string{"/health", "/health/other", "/health/live/other"} {
		resp, _ := h.request("GET", path)
		assert.Equal(t, 404, resp.StatusCode, path)
	}
	resp, _ = h.request("POST", "/health/live")
	assert.Equal(t, 404, resp.StatusCode, "other methods are answered as without the addresses")
	assert.Len(t, h.log.Messages, 4)
}

func TestHealthIsOptional(t *testing.T) {
	resolver := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: fs.NewResourcesManager(),
		Logger:          logger.CreateMockLogger(true),
	})
	status, _ := getBody(t, resolver, "/health/live")
	assert.Equal(t, 404, status)
}

// The answer is the same for every user, so a token is not looked at: checking it can
// need the database.
func TestHealthIgnoresTokens(t *testing.T) {
	tokens := []string{}
	resources := fs.NewResourcesManager()
	resources.Middlewares = append(resources.Middlewares, func(c fs.Context) error {
		tokens = append(tokens, strings.Clone(c.AuthToken()))
		return c.Next()
	})
	resources.Group("health").Add(fs.Get("ready", func(c fs.Context, _ any) (string, error) {
		return c.AuthToken(), nil
	}))
	h := newHealthTest(t, resources)

	h.request("GET", "/health/live", "Authorization", "Bearer secret")
	h.request("HEAD", "/health/live/", "Cookie", "token=secret")
	assert.Equal(t, []string{"", ""}, tokens)

	// The resource of the app needs its user.
	_, body := h.request("GET", "/health/ready", "Authorization", "Bearer secret")
	assert.Equal(t, `{"data":"secret"}`, body)
	assert.Equal(t, []string{"", "", "secret"}, tokens)
}

// Middlewares can protect files, so they need the token.
func TestHealthKeepsTokensForFiles(t *testing.T) {
	dir := tempDir(t)
	for name, test := range map[string]struct {
		static *fs.StaticFs
		token  string
	}{
		"directory":      {&fs.StaticFs{BasePath: "/", RootDir: dir}, "secret"},
		"file system":    {&fs.StaticFs{BasePath: "/", RootFS: http.Dir(dir)}, "secret"},
		"below":          {&fs.StaticFs{BasePath: "/health/", RootDir: dir}, "secret"},
		"part of a name": {&fs.StaticFs{BasePath: "/heal", RootDir: dir}, "secret"},
		"other path":     {&fs.StaticFs{BasePath: "/files", RootDir: dir}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			tokens := []string{}
			resources := fs.NewResourcesManager()
			resources.Middlewares = append(resources.Middlewares, func(c fs.Context) error {
				tokens = append(tokens, strings.Clone(c.AuthToken()))
				return c.Next()
			})
			h := newHealthTest(t, resources, test.static)
			h.request("GET", "/health/live", "Authorization", "Bearer secret")
			h.request("HEAD", "/health/live", "Cookie", "token=secret")
			assert.Equal(t, []string{test.token, test.token}, tokens)
		})
	}
}

func TestHealthDoesNotReplaceResources(t *testing.T) {
	answer := func(c fs.Context, _ any) (string, error) { return "app", nil }
	for name, add := range map[string]func(*fs.ResourcesManager){
		"group":     func(m *fs.ResourcesManager) { m.Group("health").Add(fs.Get("live", answer)) },
		"path":      func(m *fs.ResourcesManager) { m.Add(fs.Get("/health/live", answer)) },
		"parameter": func(m *fs.ResourcesManager) { m.Add(fs.Get("/:first/:second", answer)) },
		"wildcard":  func(m *fs.ResourcesManager) { m.Add(fs.Get("/*", answer)) },
	} {
		t.Run(name, func(t *testing.T) {
			resources := fs.NewResourcesManager()
			add(resources)
			h := newHealthTest(t, resources)
			h.expect("GET", "/health/live", 200, `{"data":"app"}`)
			resp, _ := h.request("HEAD", "/health/live")
			assert.Equal(t, "14", resp.Header.Get("Content-Length"))
			assert.Len(t, h.log.Messages, 2, "requests of the app are logged as before")
		})
	}

	t.Run("other method", func(t *testing.T) {
		resources := fs.NewResourcesManager()
		resources.Add(fs.Post("/health/live", answer))
		h := newHealthTest(t, resources)
		h.expect("POST", "/health/live", 200, `{"data":"app"}`)
		h.expect("GET", "/health/live", 200, bodyOK)
	})

	t.Run("middleware", func(t *testing.T) {
		resources := fs.NewResourcesManager()
		resources.Middlewares = append(resources.Middlewares, func(c fs.Context) error {
			if ctx, ok := c.(*restfulresolver.Context); ok && ctx.Path() == "/health/live" {
				return ctx.Send([]byte("app"))
			}
			return c.Next()
		})
		newHealthTest(t, resources).expect("GET", "/health/live", 200, "app")
	})
}

func TestHealthDoesNotReplaceFiles(t *testing.T) {
	dir := tempDir(t)
	require.NoError(t, utils.MkDirs(dir+"/health"))
	utils.WriteFile(dir+"/health/live", "file")
	utils.WriteFile(dir+"/index.html", "page")

	for name, static := range map[string]*fs.StaticFs{
		"directory":   {BasePath: "/", RootDir: dir},
		"below":       {BasePath: "/health", RootDir: dir + "/health"},
		"file system": {BasePath: "/", RootFS: http.Dir(dir)},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHealthTest(t, fs.NewResourcesManager(), static)
			h.expect("GET", "/health/live", 200, "file")
			h.expect("GET", "/health/ready", 503, bodyUnavailable)
		})
	}

	t.Run("single page app", func(t *testing.T) {
		h := newHealthTest(t, fs.NewResourcesManager(),
			&fs.StaticFs{BasePath: "/", RootFS: http.Dir(dir), NotFoundFile: "index.html"})
		h.expect("GET", "/health/ready", 200, "page")
	})
}
