package fastschema_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type bearer string

func (b bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(req)
}

// TestMCPOfficialClient connects over the network with the client of the SDK, which also
// checks the results with the output schemas.
func TestMCPOfficialClient(t *testing.T) {
	a := newMCPApp(t)
	key, id := a.createKey(a.editor)
	address := "http://" + a.listen() + "/api/mcp"
	connect := func(key string) (*mcp.ClientSession, error) {
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		return client.Connect(t.Context(), &mcp.StreamableClientTransport{
			Endpoint: address, HTTPClient: &http.Client{Transport: bearer(key), Timeout: 30 * time.Second}, MaxRetries: -1,
		}, nil)
	}
	_, err := connect("fsk_wrong")
	require.Error(t, err)

	session, err := connect(key)
	require.NoError(t, err)
	defer func() { _ = session.Close() }()
	tools, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	assert.Len(t, tools.Tools, 7)

	call := func(name string, args map[string]any) *mcp.CallToolResult {
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		require.NoError(t, err)
		return result
	}
	created := call("create_record", map[string]any{"schema": "post", "data": map[string]any{"title": "Gr\u00f6\u00dfe \u6e2c\u8a66"}})
	require.False(t, created.IsError)
	record := created.StructuredContent.(map[string]any)["record"].(map[string]any)
	for name, args := range map[string]map[string]any{
		"list_schemas": {}, "describe_schema": {"schema": "post"}, "list_records": {"schema": "post"},
		"get_record":    {"schema": "post", "id": record["id"]},
		"update_record": {"schema": "post", "id": record["id"], "data": map[string]any{"author": "me"}},
	} {
		assert.False(t, call(name, args).IsError, name)
	}
	assert.True(t, call("get_record", map[string]any{"schema": "post", "id": 99}).IsError)
	assert.False(t, call("delete_record", map[string]any{"schema": "post", "id": record["id"]}).IsError)

	require.Equal(t, 200, a.send("DELETE", "/api/api-key/"+id, a.root, nil).status)
	_, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_schemas"})
	require.Error(t, err, "a revoked key must stop at once")
}
