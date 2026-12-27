package fastschema_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	toolservice "github.com/fastschema/fastschema/services/tool"
	"github.com/stretchr/testify/require"
)

const postSchema = `{
	"name": "post", "namespace": "posts", "label_field": "title",
	"fields": [
		{"type": "string", "name": "title", "label": "Title", "sortable": true},
		{"type": "string", "name": "author", "label": "Author", "optional": true}
	]
}`

// apiKeyApp is a complete app with a root user, a user and the role "editor", which
// may do everything with the content.
type apiKeyApp struct {
	*fastschema.App

	t      *testing.T
	server *restfulresolver.Server
	log    *logger.MockLogger
	root   string // access tokens
	user   string
	editor *fs.Role
}

func newAPIKeyApp(t *testing.T, change ...func(app *fastschema.App, config *fs.Config)) *apiKeyApp {
	t.Helper()
	clearEnvs(t)
	dir := tempDir(t)
	require.NoError(t, utils.MkDirs(dir+"/data/schemas"))
	require.NoError(t, utils.WriteFile(dir+"/data/schemas/post.json", postSchema))
	log := logger.CreateMockLogger(true)
	config := &fs.Config{HideResourcesInfo: true, Dir: dir, Logger: log}
	for _, change := range change {
		change(nil, config)
	}
	app, err := fastschema.New(config)
	require.NoError(t, err)
	shutdownAfter(t, app)
	for _, change := range change {
		change(app, app.Config())
	}

	ctx := context.Background()
	require.NoError(t, toolservice.Setup(ctx, app.DB(), log, "admin", "admin@site.local", "admin-password"))
	require.NoError(t, app.UpdateCache(ctx))
	a := &apiKeyApp{App: app, t: t, log: log}
	a.editor = a.createRole("editor", "api.content.*", "api.realtime.*", "api.file.*", "api.role.*", "api.schema.*", "api.tool.*", "api.api-key.*")
	_, err = db.Create[*fs.User](ctx, app.DB(), entity.New().Set("username", "user").Set("provider", "local").
		Set("password", "user-password").Set("active", true).Set("roles", []*entity.Entity{entity.New(a.editor.ID)}))
	require.NoError(t, err)

	require.NoError(t, app.Resources().Init())
	a.server = restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: app.Resources(), Logger: log,
	}).Server()
	a.root, a.user = a.login("admin", "admin-password"), a.login("user", "user-password")
	return a
}

func (a *apiKeyApp) createRole(name string, resources ...string) *fs.Role {
	a.t.Helper()
	role, err := db.Create[*fs.Role](context.Background(), a.DB(), entity.New().Set("name", name))
	require.NoError(a.t, err)
	for _, resource := range resources {
		a.allow(role, resource, "allow")
	}
	return role
}

func (a *apiKeyApp) allow(role *fs.Role, resource, value string) {
	a.t.Helper()
	_, err := db.Create[*fs.Permission](context.Background(), a.DB(), entity.New().
		Set("role_id", role.ID).Set("resource", resource).Set("value", value))
	require.NoError(a.t, err)
}

func (a *apiKeyApp) login(name, password string) string {
	a.t.Helper()
	resp := a.send("POST", "/api/auth/local/login", "", map[string]any{"login": name, "password": password})
	require.Equal(a.t, 200, resp.status, resp.body)
	return resp.text("token")
}

type apiKeyResponse struct {
	status int
	header http.Header
	body   string
	data   any
}

// get returns the value at a path such as "items", "0", "name".
func (r apiKeyResponse) get(path ...any) any {
	value := r.data
	for _, step := range path {
		switch step := step.(type) {
		case string:
			object, _ := value.(map[string]any)
			value = object[step]
		case int:
			list, _ := value.([]any)
			if step >= len(list) {
				return nil
			}
			value = list[step]
		}
	}
	return value
}

func (r apiKeyResponse) text(path ...any) string {
	text, _ := r.get(path...).(string)
	return text
}

func (a *apiKeyApp) send(method, path, token string, body any, headers ...string) apiKeyResponse {
	a.t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(utils.Must(json.Marshal(body)))
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	return a.do(req)
}

func (a *apiKeyApp) do(req *http.Request) apiKeyResponse {
	a.t.Helper()
	resp, err := a.server.Test(req)
	require.NoError(a.t, err)
	defer func() { require.NoError(a.t, resp.Body.Close()) }()
	content := utils.Must(io.ReadAll(resp.Body))
	result := struct{ Data any }{}
	_ = json.Unmarshal(content, &result)
	return apiKeyResponse{resp.StatusCode, resp.Header, string(content), result.Data}
}

func (a *apiKeyApp) upload(path, token string, names ...string) apiKeyResponse {
	a.t.Helper()
	body := new(bytes.Buffer)
	form := multipart.NewWriter(body)
	for _, name := range names {
		part, err := form.CreateFormFile("file", name)
		require.NoError(a.t, err)
		content := "Some notes"
		if strings.HasSuffix(name, ".json") {
			content = strings.ReplaceAll(postSchema, "post", strings.TrimSuffix(name, ".json"))
		}
		if name == "related.json" {
			content = strings.Replace(content, `"fields": [`, `"fields": [{"type": "relation", "name": "keys", "label": "Keys",
				"relation": {"schema": "_api_key", "field": "notes", "type": "o2m", "owner": true}},`, 1)
		}
		_, err = io.WriteString(part, content)
		require.NoError(a.t, err)
	}
	require.NoError(a.t, form.Close())
	req := httptest.NewRequest(http.MethodPost, path, body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	return a.do(req)
}

// createKey creates a key as the root user.
func (a *apiKeyApp) createKey(roles ...*fs.Role) (key, id string) {
	a.t.Helper()
	resp := a.send("POST", "/api/api-key", a.root, map[string]any{
		"name": "integration", "role_ids": utils.Map(roles, func(role *fs.Role) string { return role.ID.String() }),
	})
	require.Equal(a.t, 200, resp.status, resp.body)
	return resp.text("key"), resp.text("id")
}

// setKey changes the stored key without the API.
func (a *apiKeyApp) setKey(id, field string, value any) {
	a.t.Helper()
	_, err := db.Builder[*entity.Entity](a.DB(), "_api_key").Where(db.EQ("id", id)).
		Update(context.Background(), entity.New().Set(field, value))
	require.NoError(a.t, err)
}

func (a *apiKeyApp) storedKey(id string) *entity.Entity {
	a.t.Helper()
	ctx := context.WithValue(context.Background(), "keepapikeyhash", "true") //nolint:staticcheck
	key, err := db.Builder[*entity.Entity](a.DB(), "_api_key").Where(db.EQ("id", id)).Only(ctx)
	require.NoError(a.t, err)
	return key
}

func (a *apiKeyApp) listen() (address string) {
	a.t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(a.t, err)
	go func() { _ = a.server.Listener(listener) }()
	a.t.Cleanup(func() { _ = a.server.ShutdownWithContext(utils.Must(contextWithTimeout(5 * time.Second))) })
	return listener.Addr().String()
}

func contextWithTimeout(timeout time.Duration) (context.Context, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	time.AfterFunc(timeout, cancel)
	return ctx, nil
}
