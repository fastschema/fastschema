package fastschema_test

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const mcpListTools = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`

// encoded sends a body with one header Content-Encoding for each value.
func (a *apiKeyApp) encoded(key string, body []byte, encodings ...string) apiKeyResponse {
	a.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/mcp", bytes.NewReader(body))
	for name, value := range map[string]string{
		"Content-Type": "application/json", "Accept": "application/json, text/event-stream",
		"Mcp-Protocol-Version": "2025-11-25", "Authorization": "Bearer " + key,
	} {
		req.Header.Set(name, value)
	}
	req.Header["Content-Encoding"] = encodings

	return a.do(req)
}

func TestMCPCompressedRequests(t *testing.T) {
	a := newMCPApp(t)
	key, _ := a.createKey(a.editor)
	compress := func(parts ...string) []byte {
		var body bytes.Buffer
		writer := gzip.NewWriter(&body)
		for _, part := range parts {
			_, err := writer.Write([]byte(part))
			require.NoError(t, err)
		}
		require.NoError(t, writer.Close())
		return body.Bytes()
	}
	small := compress(mcpListTools)
	for _, encodings := range [][]string{
		{"gzip"}, {"", "gzip"}, {"gzip", ""}, {"", "", "br"}, {"identity", "gzip"}, {" , gzip"}, {"GZIP"},
	} {
		resp := a.encoded(key, small, encodings...)
		assert.Equal(t, 415, resp.status, "%q %s", encodings, resp.body)
		assert.Equal(t, 401, a.encoded("fsk_wrong", small, encodings...).status, "%q", encodings)
	}
	for _, encodings := range [][]string{{""}, {"identity"}, {"Identity", ""}, {"identity, identity"}} {
		assert.Equal(t, 200, a.encoded(key, []byte(mcpListTools), encodings...).status, "%q: nothing is encoded", encodings)
	}

	const size = 64 << 20
	spaces := make([]string, 64)
	for i := range spaces {
		spaces[i] = strings.Repeat(" ", size/len(spaces))
	}
	large := compress(append(spaces, mcpListTools)...)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	resp := a.encoded(key, large, "", "gzip")
	runtime.ReadMemStats(&after)
	assert.Equal(t, 415, resp.status, resp.body)
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(size/2), "the body must not be unpacked")
}

// TestMCPRefusedMessages checks the answers to messages whose ID the server does not know.
func TestMCPRefusedMessages(t *testing.T) {
	a, started, release := newBlockedMCPApp(t)
	key, _ := a.mcpKey("one", "api.content.post.list")
	check := func(status int, answer string) {
		t.Helper()
		message := map[string]any{}
		require.NoError(t, json.Unmarshal([]byte(answer), &message), answer)
		assert.NotContains(t, message, "id", status)
		assert.Contains(t, message, "error", status)
	}
	large := strings.Repeat(" ", 1<<20) + mcpListTools
	for status, body := range map[int]string{400: "[" + mcpListTools + "]", 413: large} {
		got, _, answer := a.raw(key, body)
		require.Equal(t, status, got, answer)
		check(status, answer)
	}
	status, _, answer := a.raw(key, mcpListTools, "Content-Encoding", "gzip")
	require.Equal(t, 415, status)
	check(status, answer)

	done := make(chan struct{})
	for range 8 {
		go func() {
			defer func() { done <- struct{}{} }()
			a.tool(key, "list_records", map[string]any{"schema": "post", "count": false})
		}()
	}
	require.Eventually(t, func() bool { return started.Load() == 8 }, 20*time.Second, 5*time.Millisecond)
	// The key has no slot left, so the server does not look at these messages.
	for _, body := range []string{mcpListTools, large, "[]", "{"} {
		status, _, answer = a.raw(key, body)
		assert.Equal(t, 429, status, answer)
		check(status, answer)
	}
	status, _, _ = a.raw(key, mcpListTools, "Content-Encoding", "gzip")
	assert.Equal(t, 429, status)
	close(release)
	for range 8 {
		<-done
	}
}

func TestMCPRequestIDs(t *testing.T) {
	a := newMCPApp(t)
	key, _ := a.createKey(a.editor)
	call := func(id string) (int, string) {
		status, _, answer := a.raw(key, `{"jsonrpc":"2.0",`+id+`"method":"tools/call","params":{"id":1,"name":"create_record",`+
			`"arguments":{"schema":"post","data":{"title":"x"}}}}`, "Mcp-Protocol-Version", "2025-11-25")
		return status, answer
	}
	for _, id := range []string{
		`"id":1.5,`, `"id":1.0,`, `"id":1e3,`, `"id":-0,`, `"id":99999999999999999999999,`, `"id":9223372036854775808,`,
		`"id":-9223372036854775809,`, `"id":null,`, `"id":true,`, `"id":[1],`, `"id":{},`, `"id":"\ud800",`,
		`"id":1.5,"ID":1,`, `"ID":1,"id":1.5,`, `"\u0069d":1.5,`, `"id":1,"id":1.5,`,
	} {
		status, answer := call(id)
		assert.Equal(t, 400, status, id+answer)
		assert.Contains(t, answer, `"code":-32600`, id)
		assert.NotContains(t, answer, `"id"`, id)
	}
	assert.InDelta(t, 0, a.send("GET", "/api/content/post", a.root, nil).get("total"), 0, "no tool must run")

	for _, id := range []string{`1`, `0`, `-1`, `9223372036854775807`, `-9223372036854775808`, `""`, `"1.5"`, `"a \"<&\u00e9"`} {
		status, answer := call(`"id":` + id + `,`)
		require.Equal(t, 200, status, answer)
		message := struct{ ID json.RawMessage }{}
		require.NoError(t, json.Unmarshal([]byte(answer), &message))
		assert.JSONEq(t, id, string(message.ID))
		if id[0] != '"' {
			assert.Equal(t, id, string(message.ID))
		}
	}
	status, _, answer := a.raw(key, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, "Mcp-Protocol-Version", "2025-11-25")
	assert.Equal(t, 202, status, answer)
}

func TestMCPLongQueries(t *testing.T) {
	a := newMCPApp(t)
	key, _ := a.mcpKey("reader", "api.content.post.list")
	filter := func(size int) json.RawMessage {
		const empty = `{"title":""}`
		return json.RawMessage(`{"title":"` + strings.Repeat("x", size-len(empty)) + `"}`)
	}
	sort := func(size int) string { return strings.Repeat("title,", size/6) + strings.Repeat("x", size%6) }
	const limit = 8192
	for name, args := range map[string]map[string]any{
		"filter": {"schema": "post", "filter": filter(limit + 1)},
		"sort":   {"schema": "post", "sort": sort(limit + 1)},
	} {
		result := a.tool(key, "list_records", args)
		assert.Equal(t, 400, result.Status, result.Text)
		assert.Contains(t, string(result.Error), `\"`+name+`\" must not be larger than 8192 bytes`)
	}
	result := a.tool(key, "list_records", map[string]any{"schema": "post", "filter": filter(limit)})
	assert.False(t, result.IsError, result.Text)
	assert.NotContains(t, a.tool(key, "list_records", map[string]any{"schema": "post", "sort": sort(limit)}).Text, "larger")

	// One text can name many fields.
	result = a.tool(key, "list_records", map[string]any{"schema": "post", "select": []string{strings.Repeat("title,", 100) + "title"}})
	assert.Equal(t, 400, result.Status, result.Text)
	assert.Contains(t, string(result.Error), "100 fields")
}
