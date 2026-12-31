package fastschema_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

const articleSchema = `{
	"name": "article", "namespace": "articles", "label_field": "title",
	"fields": [
		{"type": "string", "name": "title", "label": "Title", "sortable": true},
		{"type": "text", "name": "body", "label": "Body", "optional": true},
		{"type": "string", "name": "hidden", "label": "Hidden", "optional": true, "getter": "$undefined"},
		{"type": "json", "name": "meta", "label": "Meta", "optional": true}
	]
}`

// webhookApp is a complete app with a root user, a user who has every permission, and
// a receiver on this machine.
type webhookApp struct {
	*fastschema.App

	t      *testing.T
	server *restfulresolver.Server
	log    *logger.MockLogger
	root   string // access tokens
	user   string
	target *receiver
}

// received is a request to the receiver.
type received struct {
	header http.Header
	body   string
	data   map[string]any
}

type receiver struct {
	*httptest.Server

	mu       sync.Mutex
	requests []received
	answer   http.HandlerFunc // default: 200
}

func newReceiver(t *testing.T) *receiver {
	t.Helper()
	r := &receiver{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		data := map[string]any{}
		_ = json.Unmarshal(body, &data)
		r.mu.Lock()
		r.requests = append(r.requests, received{req.Header, string(body), data})
		answer := r.answer
		r.mu.Unlock()
		if answer != nil {
			answer(w, req)
		}
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *receiver) setAnswer(answer http.HandlerFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = answer
}

func (r *receiver) all() []received {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]received{}, r.requests...)
}

// patience is the limit for what must happen. It is only reached if a test fails, so it
// can be long enough for a busy machine.
const patience = 30 * time.Second

// wait returns the requests as soon as there are n.
func (r *receiver) wait(t *testing.T, n int) []received {
	t.Helper()
	require.Eventually(t, func() bool { return len(r.all()) >= n }, patience, 10*time.Millisecond, "requests: %d", len(r.all()))
	return r.all()
}

func newWebhookApp(t *testing.T, change ...func(config *fs.Config)) *webhookApp {
	t.Helper()
	clearEnvs(t)
	dir := tempDir(t)
	require.NoError(t, utils.MkDirs(dir+"/data/schemas"))
	require.NoError(t, utils.WriteFile(dir+"/data/schemas/article.json", articleSchema))
	log := logger.CreateMockLogger(true)
	config := &fs.Config{
		HideResourcesInfo: true, Dir: dir, Logger: log, AppKey: strings.Repeat("k", 32),
		WebhookConfig:  &fs.WebhookConfig{Enabled: true},
		OutboundConfig: &fs.OutboundConfig{AllowedNetworks: []string{"127.0.0.1"}},
	}
	for _, change := range change {
		change(config)
	}
	app, err := fastschema.New(config)
	require.NoError(t, err)
	shutdownAfter(t, app)

	ctx := context.Background()
	require.NoError(t, toolservice.Setup(ctx, app.DB(), log, "admin", "admin@site.local", "admin-password"))
	require.NoError(t, app.UpdateCache(ctx))
	a := &webhookApp{App: app, t: t, log: log, target: newReceiver(t)}
	role, err := db.Create[*fs.Role](ctx, app.DB(), entity.New().Set("name", "editor"))
	require.NoError(t, err)
	for _, resource := range []string{"api.content.*", "api.schema.*", "api.tool.*", "api.webhook.*", "api.realtime.*", "api.config"} {
		_, err := db.Create[*fs.Permission](ctx, app.DB(), entity.New().
			Set("role_id", role.ID).Set("resource", resource).Set("value", "allow"))
		require.NoError(t, err)
	}
	_, err = db.Create[*fs.User](ctx, app.DB(), entity.New().Set("username", "user").Set("provider", "local").
		Set("password", "user-password").Set("active", true).Set("roles", []*entity.Entity{entity.New(role.ID)}))
	require.NoError(t, err)

	require.NoError(t, app.Resources().Init())
	a.server = restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: app.Resources(), Logger: log,
	}).Server()
	a.root, a.user = a.login("admin", "admin-password"), a.login("user", "user-password")
	return a
}

// start starts the sender.
func (a *webhookApp) start() *webhookApp {
	a.t.Helper()
	_, err := a.HTTPAdaptor()
	require.NoError(a.t, err)
	return a
}

func (a *webhookApp) login(name, password string) string {
	a.t.Helper()
	resp := a.send("POST", "/api/auth/local/login", "", map[string]any{"login": name, "password": password})
	require.Equal(a.t, 200, resp.status, resp.body)
	return resp.text("token")
}

type webhookResponse struct {
	status int
	header http.Header
	body   string
	data   any
}

// get returns the value at a path such as "items", 0, "name".
func (r webhookResponse) get(path ...any) any {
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

func (r webhookResponse) text(path ...any) string {
	text, _ := r.get(path...).(string)
	return text
}

func (a *webhookApp) send(method, path, token string, body any) webhookResponse {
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
	return a.do(req)
}

// ok sends a request of the root user that must succeed.
func (a *webhookApp) ok(method, path string, body any) webhookResponse {
	a.t.Helper()
	resp := a.send(method, path, a.root, body)
	require.Equal(a.t, 200, resp.status, "%s %s: %s", method, path, resp.body)
	return resp
}

func (a *webhookApp) do(req *http.Request) webhookResponse {
	a.t.Helper()
	resp, err := a.server.Test(req, 30_000)
	require.NoError(a.t, err)
	defer func() { require.NoError(a.t, resp.Body.Close()) }()
	content := utils.Must(io.ReadAll(resp.Body))
	result := struct{ Data any }{}
	_ = json.Unmarshal(content, &result)
	return webhookResponse{resp.StatusCode, resp.Header, string(content), result.Data}
}

func (a *webhookApp) upload(path, name, content string) webhookResponse {
	a.t.Helper()
	body := new(bytes.Buffer)
	form := multipart.NewWriter(body)
	part, err := form.CreateFormFile("file", name)
	require.NoError(a.t, err)
	_, err = io.WriteString(part, content)
	require.NoError(a.t, err)
	require.NoError(a.t, form.Close())
	req := httptest.NewRequest(http.MethodPost, path, body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+a.root)
	return a.do(req)
}

var allEvents = []string{"content.create", "content.update", "content.delete"}

// createWebhook creates a webhook for the receiver, for all events of the schemas.
func (a *webhookApp) createWebhook(schemas ...string) (id, secret string) {
	a.t.Helper()
	resp := a.ok("POST", "/api/webhook", map[string]any{
		"name": "hook", "url": a.target.URL + "/hook?token=url-token", "schemas": schemas, "events": allEvents,
	})
	return resp.text("id"), resp.text("secret")
}

func (a *webhookApp) createArticle(title string) string {
	a.t.Helper()
	resp := a.ok("POST", "/api/content/article", map[string]any{"title": title, "hidden": "hidden-value"})
	id, _ := json.Marshal(resp.get("id"))
	return strings.Trim(string(id), `"`)
}

func (a *webhookApp) deliveries() []*fs.WebhookDelivery {
	a.t.Helper()
	deliveries, err := db.Builder[*fs.WebhookDelivery](a.DB()).Order("id").Get(context.Background())
	require.NoError(a.t, err)
	return deliveries
}

// waitStatus waits until the delivery has the status.
func (a *webhookApp) waitStatus(id, status string) webhookResponse {
	a.t.Helper()
	var resp webhookResponse
	require.Eventually(a.t, func() bool {
		resp = a.ok("GET", "/api/webhook/delivery/"+id, nil)
		return resp.text("status") == status
	}, patience, 20*time.Millisecond, "%s", resp.body)
	return resp
}

// returnsInTime calls f, which would wait much longer if it did not work.
func returnsInTime(t *testing.T, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(patience):
		t.Fatal("it does not return")
	}
}

func contextFor(timeout time.Duration) (context.Context, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	time.AfterFunc(2*timeout, cancel)
	return ctx, nil
}
