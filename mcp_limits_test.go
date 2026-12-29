package fastschema_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auditlog"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	mcpservice "github.com/fastschema/fastschema/services/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newBlockedMCPApp returns an app in which queries of posts wait until release is closed
// or their context ends.
func newBlockedMCPApp(t *testing.T) (a *apiKeyApp, started *atomic.Int32, release chan struct{}) {
	t.Helper()
	started, release = &atomic.Int32{}, make(chan struct{})
	a = newMCPApp(t, func(app *fastschema.App, _ *fs.Config) {
		if app == nil {
			return
		}
		app.OnPreDBQuery(func(ctx context.Context, option *db.QueryOption) error {
			if option.Schema == nil || option.Schema.Name != "post" {
				return nil
			}
			started.Add(1)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	})

	return a, started, release
}

func TestMCPConcurrencyLimit(t *testing.T) {
	a, started, release := newBlockedMCPApp(t)
	key, _ := a.mcpKey("one", "api.content.post.list")
	other, _ := a.mcpKey("two", "api.content.post.list")
	args := map[string]any{"schema": "post", "count": false}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { assert.False(t, a.tool(key, "list_records", args).IsError) })
	}
	require.Eventually(t, func() bool { return started.Load() == 8 }, 20*time.Second, 5*time.Millisecond)

	refused := a.mcp(key, "tools/list", nil)
	assert.Equal(t, 429, refused.status, refused.body)
	assert.Equal(t, "1", refused.header.Get("Retry-After"))
	assert.Len(t, a.toolNames(other), 3, "another key has its own limit")
	assert.Equal(t, 401, a.mcp("fsk_wrong", "tools/list", nil).status)
	close(release)
	wg.Wait()
	assert.Len(t, a.toolNames(key), 3, "the limit is for requests at the same time")
}

func TestMCPTimeout(t *testing.T) {
	a, _, _ := newBlockedMCPApp(t)
	a.Services().MCP().Configure(mcpservice.Options{
		APIPath: "/api", Timeout: 100 * time.Millisecond, OriginAllowed: func(string) bool { return false },
	})
	key, _ := a.mcpKey("one", "api.content.post.*")
	start := time.Now()
	result := a.tool(key, "list_records", map[string]any{"schema": "post"})
	assert.True(t, result.IsError)
	assert.Equal(t, 504, result.Status, result.Text)
	assert.Contains(t, result.Text, "longer than 100ms")
	assert.Less(t, time.Since(start), 10*time.Second)
}

func TestMCPAnswerSize(t *testing.T) {
	a := newMCPApp(t)
	key, _ := a.mcpKey("one", "api.content.*")
	large := strings.Repeat("x", 300<<10)

	created := a.tool(key, "create_record", map[string]any{"schema": "post", "data": map[string]any{"title": "t", "author": large}})
	require.False(t, created.IsError, created.Text)
	assert.Contains(t, created.text("message"), "The change is stored")
	listed := a.tool(key, "list_records", map[string]any{"schema": "post"})
	assert.True(t, listed.IsError)
	assert.Equal(t, 413, listed.Status)
	assert.Less(t, len(listed.body), 1000)
	listed = a.tool(key, "list_records", map[string]any{"schema": "post", "select": []string{"id", "title"}})
	require.False(t, listed.IsError, listed.Text)
	id := listed.get("items", 0, "id")
	got := a.tool(key, "get_record", map[string]any{"schema": "post", "id": id})
	assert.Equal(t, 413, got.Status)

	// A record has at most 20 related records.
	for i := range 25 {
		resp := a.send("POST", "/api/content/note", a.root, map[string]any{"text": fmt.Sprint(i), "post": map[string]any{"id": id}})
		require.Equal(t, 200, resp.status, resp.body)
	}
	for _, field := range []string{"notes", "notes.text", "notes.post.title"} {
		got = a.tool(key, "get_record", map[string]any{"schema": "post", "id": id, "select": []string{"id", field}})
		require.False(t, got.IsError, got.Text)
		assert.Len(t, got.get("record", "notes"), 20, field)
	}
}

// TestMCPSideEffects checks that a write does the same as a write of the REST API.
func TestMCPSideEffects(t *testing.T) {
	var created []string
	a := newMCPApp(t, func(app *fastschema.App, _ *fs.Config) {
		if app == nil {
			return
		}
		app.OnPostDBCreate(func(ctx context.Context, s *schema.Schema, data *entity.Entity, _ any) error {
			if s.Name == "post" {
				actor := auditlog.ActorFromContext(ctx)
				created = append(created, strings.Join([]string{actor.UserType, actor.UserID.String(), actor.IP, actor.Method, actor.Path}, " ")+" "+data.GetString("title"))
			}
			return nil
		})
	})
	key, id := a.createKey(a.editor)
	resp := a.mcp(key, "tools/call", map[string]any{
		"name": "create_record", "arguments": map[string]any{"schema": "post", "data": map[string]any{"title": "by MCP"}},
	}, "X-Request-Id", "request-1")
	require.Equal(t, 200, resp.status, resp.body)
	require.Equal(t, 200, a.send("POST", "/api/content/post", key, map[string]any{"title": "by REST"}, "X-Request-Id", "request-2").status)
	require.Len(t, created, 2)
	assert.Equal(t, strings.Replace(created[1], "REST", "MCP", 1), created[0])

	entries := a.send("GET", "/api/tool/activity?actor_type=api_key", a.root, nil)
	require.InDelta(t, 2, entries.get("total"), 0, entries.body)
	for i := range 2 {
		assert.Equal(t, id, entries.text("items", i, "actor_id"))
		assert.Equal(t, "post", entries.text("items", i, "schema_name"))
	}
}

func TestMCPRowFilterOfAHook(t *testing.T) {
	a := newMCPApp(t, func(app *fastschema.App, _ *fs.Config) {
		if app == nil {
			return
		}
		app.OnPreDBQuery(func(ctx context.Context, option *db.QueryOption) error {
			actor := auditlog.ActorFromContext(ctx)
			if option.Schema != nil && option.Schema.Name == "post" && actor != nil && actor.UserType == "api_key" {
				*option.Predicates = append(*option.Predicates, db.EQ("author", "me"))
			}
			return nil
		})
	})
	for _, author := range []string{"me", "you"} {
		require.Equal(t, 200, a.send("POST", "/api/content/post", a.root, map[string]any{"title": author, "author": author}).status)
	}
	key, _ := a.mcpKey("reader", "api.content.post.list", "api.content.post.detail")
	rest := a.send("GET", "/api/content/post?limit=10&page=1", key, nil)
	result := a.tool(key, "list_records", map[string]any{"schema": "post"})
	assert.Equal(t, rest.data, result.Structured)
	assert.Len(t, result.get("items"), 1)
	for id := 1; id <= 2; id++ {
		rest := a.send("GET", fmt.Sprintf("/api/content/post/%d", id), key, nil)
		result := a.tool(key, "get_record", map[string]any{"schema": "post", "id": id})
		assert.Equal(t, rest.status != 200, result.IsError, id)
	}
}

func TestMCPLogs(t *testing.T) {
	a := newMCPApp(t)
	key, _ := a.createKey(a.editor)
	before := len(a.log.All())
	require.False(t, a.tool(key, "create_record", map[string]any{"schema": "post", "data": map[string]any{"title": "private-content"}}).IsError)
	require.False(t, a.tool(key, "list_records", map[string]any{"schema": "post", "filter": map[string]any{"title": "private-content"}}).IsError)
	a.tool(key, "list_records", map[string]any{"schema": "post", "filter": map[string]any{"private-content": 1}})
	require.True(t, a.tool(key, "create_record", map[string]any{"schema": "post", "data": map[string]any{"private-content": "x"}}).IsError)
	a.send("POST", "/api/mcp?key="+key+"&token="+key+"&other="+key, "", nil)
	logged := string(utils.Must(json.Marshal(a.log.All()[before:])))
	assert.Contains(t, logged, "/api/content/post")
	assert.NotContains(t, logged, key[len("fsk_123456789012_"):])
	assert.NotContains(t, logged, "private-content")
}

func TestMCPPanicOfAHook(t *testing.T) {
	a := newMCPApp(t, func(app *fastschema.App, _ *fs.Config) {
		if app != nil {
			app.OnPreDBQuery(func(_ context.Context, option *db.QueryOption) error {
				if option.Schema != nil && option.Schema.Name == "post" {
					panic("inside of the app")
				}
				return nil
			})
		}
	})
	key, _ := a.mcpKey("reader", "api.content.post.list")
	rest := a.send("GET", "/api/content/post?limit=10&page=1", key, nil)
	result := a.tool(key, "list_records", map[string]any{"schema": "post"})
	assert.True(t, result.IsError)
	assert.Equal(t, rest.status, result.Status)
	assert.NotContains(t, result.body, "inside of the app")
	assert.Len(t, a.toolNames(key), 3)
}
