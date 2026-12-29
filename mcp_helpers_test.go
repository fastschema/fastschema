package fastschema_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/require"
)

const mcpVersion = "2026-07-28"

const mcpNoteSchema = `{
	"name": "note", "namespace": "notes", "label_field": "text",
	"fields": [
		{"type": "string", "name": "text", "label": "Text", "sortable": true, "validation": {"max_length": 20}},
		{"type": "string", "name": "code", "label": "Code", "unique": true, "optional": true},
		{"type": "string", "name": "internal", "label": "Internal", "optional": true, "getter": "$undefined"},
		{"type": "enum", "name": "state", "label": "State", "optional": true,
			"enums": [{"value": "draft", "label": "Draft"}, {"value": "done", "label": "Done"}]},
		{"type": "relation", "name": "post", "label": "Post", "optional": true,
			"relation": {"schema": "post", "field": "notes", "type": "o2m", "owner": false, "optional": true}}
	]
}`

// newMCPApp is newAPIKeyApp with MCP and the schema "note", which belongs to "post".
func newMCPApp(t *testing.T, change ...func(app *fastschema.App, config *fs.Config)) *apiKeyApp {
	t.Helper()
	turnOn := func(app *fastschema.App, config *fs.Config) {
		if app != nil {
			return
		}
		t.Setenv("MCP_ENABLED", "true")
		require.NoError(t, utils.WriteFile(config.Dir+"/data/schemas/note.json", mcpNoteSchema))
		require.NoError(t, utils.WriteFile(config.Dir+"/data/schemas/post.json", mcpPostSchema))
	}

	return newAPIKeyApp(t, append([]func(*fastschema.App, *fs.Config){turnOn}, change...)...)
}

const mcpPostSchema = `{
	"name": "post", "namespace": "posts", "label_field": "title",
	"fields": [
		{"type": "string", "name": "title", "label": "Title", "sortable": true},
		{"type": "string", "name": "author", "label": "Author", "optional": true},
		{"type": "relation", "name": "notes", "label": "Notes", "optional": true,
			"relation": {"schema": "note", "field": "post", "type": "o2m", "owner": true, "optional": true}}
	]
}`

// mcpKey creates a role with the permissions and a key for it.
func (a *apiKeyApp) mcpKey(name string, resources ...string) (key string, role *fs.Role) {
	a.t.Helper()
	role = a.createRole(name, resources...)
	require.NoError(a.t, a.UpdateCache(a.t.Context()))
	key, _ = a.createKey(role)

	return key, role
}

func mcpHeaders(method, name string) []string {
	headers := []string{
		"Accept", "application/json, text/event-stream",
		"Mcp-Protocol-Version", mcpVersion, "Mcp-Method", method,
	}
	if name != "" {
		headers = append(headers, "Mcp-Name", name)
	}

	return headers
}

// mcp sends one request of the current protocol version.
func (a *apiKeyApp) mcp(key, method string, params map[string]any, headers ...string) apiKeyResponse {
	a.t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	params["_meta"] = map[string]any{
		"io.modelcontextprotocol/protocolVersion":    mcpVersion,
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}
	name, _ := params["name"].(string)

	return a.send(http.MethodPost, "/api/mcp", key,
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params},
		append(mcpHeaders(method, name), headers...)...)
}

type mcpToolResult struct {
	apiKeyResponse

	IsError    bool
	Text       string
	Structured any
	Status     int             // of the REST request, if the tool failed
	Error      json.RawMessage // of the REST request, if the tool failed
}

// rawArguments is the name of the only argument if it has all of them as JSON.
const rawArguments = "raw"

// tool calls a tool. The call itself must succeed, but the tool can fail.
func (a *apiKeyApp) tool(key, name string, args map[string]any) mcpToolResult {
	a.t.Helper()
	var arguments any = args
	if raw, ok := args[rawArguments]; ok {
		arguments = raw
	}
	resp := a.mcp(key, "tools/call", map[string]any{"name": name, "arguments": arguments})
	require.Equal(a.t, 200, resp.status, resp.body)
	answer := struct {
		Result struct {
			IsError           bool
			StructuredContent any
			Content           []struct{ Type, Text string }
		}
	}{}
	require.NoError(a.t, json.Unmarshal([]byte(resp.body), &answer))
	require.Len(a.t, answer.Result.Content, 1, resp.body)
	result := mcpToolResult{
		apiKeyResponse: resp, IsError: answer.Result.IsError,
		Text: answer.Result.Content[0].Text, Structured: answer.Result.StructuredContent,
	}
	if result.IsError {
		failed := struct {
			Status int
			Error  json.RawMessage
		}{}
		_ = json.Unmarshal([]byte(result.Text), &failed)
		result.Status, result.Error = failed.Status, failed.Error
	}
	result.data = result.Structured

	return result
}

// toolNames returns the tools that tools/list has for the key.
func (a *apiKeyApp) toolNames(key string) []string {
	a.t.Helper()
	resp := a.mcp(key, "tools/list", nil)
	require.Equal(a.t, 200, resp.status, resp.body)
	answer := struct {
		Result struct{ Tools []struct{ Name string } }
	}{}
	require.NoError(a.t, json.Unmarshal([]byte(resp.body), &answer))

	return utils.Map(answer.Result.Tools, func(tool struct{ Name string }) string { return tool.Name })
}
