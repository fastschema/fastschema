package restfulresolver_test

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	fhws "github.com/fasthttp/websocket"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	rr "github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newAdaptorServer(t *testing.T, wrap func(http.Handler) http.Handler) *httptest.Server {
	t.Helper()
	resources := fs.NewResourcesManager()
	resources.Add(
		fs.NewResource("echo", func(c fs.Context, _ any) (any, error) {
			client := c.WSClient()
			for {
				_, message, err := client.Read()
				if err != nil {
					return nil, nil //nolint:nilerr
				}
				answer := fmt.Sprintf("%s %s %s %s", c.Arg("room"), c.Header("X-Test"), c.IP(), message)
				if err := client.Write([]byte(answer)); err != nil {
					return nil, err
				}
			}
		}, &fs.Meta{WS: "/echo/:room", Public: true}),
		fs.Post("body", func(c fs.Context, _ any) (string, error) {
			body, err := c.Body()
			return string(body), err
		}, &fs.Meta{Public: true}),
	)
	require.NoError(t, resources.Init())
	handler, err := rr.NewRestfulResolver(&rr.ResolverConfig{
		ResourceManager: resources,
		Logger:          logger.CreateMockLogger(true),
	}).HTTPAdaptor()
	require.NoError(t, err)

	server := httptest.NewServer(wrap(handler))
	t.Cleanup(server.Close)
	return server
}

func same(handler http.Handler) http.Handler { return handler }

func TestHTTPAdaptorWebSocket(t *testing.T) {
	server := newAdaptorServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// A proxy or a middleware can know the address of the client better.
			r.RemoteAddr = "192.0.2.7:1234"
			next.ServeHTTP(w, r)
		})
	})
	conn, resp, err := fhws.DefaultDialer.Dial(
		"ws"+strings.TrimPrefix(server.URL, "http")+"/echo/a%20b", http.Header{"X-Test": {"header"}},
	)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	assert.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)

	require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))
	for _, message := range []string{"one", strings.Repeat("x", 10_000)} {
		require.NoError(t, conn.WriteMessage(fhws.TextMessage, []byte(message)))
		_, answer, err := conn.ReadMessage()
		require.NoError(t, err)
		assert.True(t, strings.HasSuffix(string(answer), " header 192.0.2.7 "+message), "%.60s", answer)
	}
}

// The connection must not be used for other requests, which would not reach the
// middlewares of the caller.
func TestHTTPAdaptorRefusedUpgrade(t *testing.T) {
	server := newAdaptorServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/body" {
				http.Error(w, "blocked", http.StatusTeapot)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	require.NoError(t, conn.SetDeadline(time.Now().Add(10*time.Second)))

	_, err = io.WriteString(conn, "GET /missing HTTP/1.1\r\nHost: localhost\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"+
		"POST /body HTTP/1.1\r\nHost: localhost\r\nContent-Length: 6\r\n\r\nsecret")
	require.NoError(t, err)
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, nil)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)

	rest, _ := io.ReadAll(reader)
	assert.NotContains(t, string(rest), "secret")
}

func TestHTTPAdaptorUpgradeWithoutConnection(t *testing.T) {
	server := newAdaptorServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(struct{ http.ResponseWriter }{w}, r)
		})
	})
	_, resp, err := fhws.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/echo/a", nil)
	require.Error(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusNotImplemented, resp.StatusCode)
}

func TestHTTPAdaptorRequest(t *testing.T) {
	server := newAdaptorServer(t, same)
	resp, err := http.Post(server.URL+"/body", "text/plain", strings.NewReader("hello"))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.JSONEq(t, `{"data":"hello"}`, string(body))
}
