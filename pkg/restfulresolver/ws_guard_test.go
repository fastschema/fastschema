package restfulresolver_test

import (
	"net/http"
	"testing"
	"time"

	fhws "github.com/fasthttp/websocket"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startGuardedWSServer starts a server whose websocket sends the token of the
// request and stays open until the client closes it.
func startGuardedWSServer(t *testing.T, config restfulresolver.Config) string {
	t.Helper()
	config.Logger = logger.CreateMockLogger()
	server := restfulresolver.New(config)
	restfulresolver.RegisterResourceRoutes([]*fs.Resource{
		fs.NewResource("ws", func(c fs.Context, _ any) (any, error) {
			_ = c.WSClient().Write([]byte(c.AuthToken()))
			_, _, _ = c.WSClient().Read()
			return nil, nil
		}, &fs.Meta{WS: "/ws"}),
	}, server.Group("", nil), nil)
	address, _ := listen(t, server)
	t.Cleanup(func() { assert.NoError(t, server.Shutdown()) })
	return address
}

func TestWSOrigin(t *testing.T) {
	origins, err := restfulresolver.ParseWebSocketOrigins([]string{"https://App.example.com:443/path"})
	require.NoError(t, err)
	address := startGuardedWSServer(t, restfulresolver.Config{WebSocketOrigins: origins})
	open := startGuardedWSServer(t, restfulresolver.Config{WebSocketOrigins: []string{"*"}})

	const cookie = "token=cookie"
	for _, tt := range []struct {
		name     string
		address  string
		header   http.Header
		protocol []string
		token    string
		refused  bool
	}{
		{name: "same host", header: http.Header{"Origin": {"http://" + address}, "Cookie": {cookie}}, token: "cookie"},
		{name: "other port", header: http.Header{"Origin": {"http://127.0.0.1:1"}, "Cookie": {cookie}}, token: "cookie"},
		{name: "configured", header: http.Header{"Origin": {"https://app.example.com"}, "Cookie": {cookie}}, token: "cookie"},
		{name: "host of the proxy", header: http.Header{"Origin": {"https://public.example"}, "X-Forwarded-Host": {"public.example"}, "Cookie": {cookie}}, token: "cookie"},
		{name: "not a browser", header: http.Header{"Cookie": {cookie}}, token: "cookie"},
		{name: "all origins", address: open, header: http.Header{"Origin": {"https://other.example"}, "Cookie": {cookie}}, token: "cookie"},
		{name: "other site", header: http.Header{"Origin": {"https://other.example"}, "Cookie": {cookie}}, refused: true},
		{name: "other scheme", header: http.Header{"Origin": {"http://app.example.com"}, "Cookie": {cookie}}, refused: true},
		{name: "similar host", header: http.Header{"Origin": {"https://app.example.com.other.example"}, "Cookie": {cookie}}, refused: true},
		{name: "opaque origin", header: http.Header{"Origin": {"null"}, "Cookie": {cookie}}, refused: true},
		{name: "empty subprotocol", header: http.Header{"Origin": {"https://other.example"}, "Cookie": {cookie}, "Sec-Websocket-Protocol": {"Authorization,"}}, refused: true},
		{name: "without a login", header: http.Header{"Origin": {"https://other.example"}}},
		{name: "subprotocol", header: http.Header{"Origin": {"https://other.example"}}, protocol: []string{"Authorization", "own"}, token: "own"},
		// The page may only use its own token, not the cookie.
		{name: "subprotocol and cookie", header: http.Header{"Origin": {"https://other.example"}, "Cookie": {cookie}}, protocol: []string{"Authorization", "own"}, token: "own"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.address == "" {
				tt.address = address
			}
			conn, resp, err := (&fhws.Dialer{Subprotocols: tt.protocol}).Dial("ws://"+tt.address+"/ws", tt.header)
			require.NotNil(t, resp, "%v", err)
			defer closeResponse(t, resp)
			if tt.refused {
				assert.Error(t, err)
				assert.Equal(t, http.StatusForbidden, resp.StatusCode)
				return
			}
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			_, token, err := conn.ReadMessage()
			require.NoError(t, err)
			assert.Equal(t, tt.token, string(token))
		})
	}

	for _, invalid := range []string{"app.example.com", "https://", "://", ""} {
		_, err := restfulresolver.ParseWebSocketOrigins([]string{invalid})
		assert.ErrorContains(t, err, "invalid websocket origin", invalid)
	}
}

func TestWSConnectionLimit(t *testing.T) {
	address := "ws://" + startGuardedWSServer(t, restfulresolver.Config{MaxWebSocketConnections: 2}) + "/ws"
	first, second := dialWS(t, address), dialWS(t, address)
	defer func() { _ = second.Close() }()
	for _, conn := range []*fhws.Conn{first, second} {
		_, _, err := conn.ReadMessage()
		require.NoError(t, err)
	}

	_, resp, err := fhws.DefaultDialer.Dial(address, nil)
	require.Error(t, err)
	require.NotNil(t, resp)
	closeResponse(t, resp)
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)

	// A closed connection makes room for another one.
	require.NoError(t, first.Close())
	require.Eventually(t, func() bool {
		conn, resp, err := fhws.DefaultDialer.Dial(address, nil)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if err != nil {
			return false
		}
		return conn.Close() == nil
	}, 10*time.Second, 20*time.Millisecond)
}
