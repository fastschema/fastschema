package restfulresolver_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	fhws "github.com/fasthttp/websocket"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newWSResolver(t *testing.T, maxBodySize int, resources ...*fs.Resource) (string, *logger.MockLogger) {
	t.Helper()
	mockLogger := logger.CreateMockLogger(true)
	manager := fs.NewResourcesManager()
	manager.Middlewares = append(manager.Middlewares, func(c fs.Context) error {
		c.Local("trace", c.TraceID())
		return c.Next()
	})
	manager.Add(resources...)
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager:    manager,
		Logger:             mockLogger,
		MaxRequestBodySize: maxBodySize,
	}).Server()
	address, _ := listen(t, server)
	t.Cleanup(func() { assert.NoError(t, server.Shutdown()) })

	return address, mockLogger
}

func openWS(t *testing.T, url string, header http.Header) *fhws.Conn {
	t.Helper()
	conn, resp, err := fhws.DefaultDialer.Dial(url, header)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(20*time.Second)))
	return conn
}

// The handler of a websocket runs after the request is finished, so it must not
// see the requests that the server handles in the meantime.
func TestWSContextKeepsItsRequest(t *testing.T) {
	describe := func(c fs.Context) string {
		request := c.(interface {
			Method() string
			Path() string
		})
		return strings.Join([]string{
			c.AuthToken(), c.Header("X-Name"), c.Cookie("name"), c.Arg("name"), c.Args()["id"], c.IP(), c.TraceID(),
			fmt.Sprint(c.Value("trace")), request.Method(), request.Path(), fmt.Sprint(c.Err()),
		}, " ")
	}
	address, _ := newWSResolver(t, 0,
		fs.WS("/ws/:id", func(c fs.Context, _ any) (any, error) {
			for {
				if _, _, err := c.WSClient().Read(); err != nil {
					return nil, nil
				}
				if err := c.WSClient().Write([]byte(describe(c))); err != nil {
					return nil, err
				}
			}
		}, &fs.Meta{WS: "/ws/:id"}),
		fs.Get("other", func(c fs.Context, _ any) (string, error) { return "", nil }),
	)

	header := func(name string) http.Header {
		return http.Header{
			"Authorization": {"Bearer token-" + name}, "X-Name": {name}, "Cookie": {"name=" + name}, "X-Request-Id": {"trace-" + name},
		}
	}
	conns := map[string]*fhws.Conn{}
	for _, name := range []string{"first", "second", "third"} {
		conns[name] = openWS(t, fmt.Sprintf("ws://%s/ws/%s?name=%s", address, name, name), header(name))
	}
	for i := range 20 {
		req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s/other?name=other%d", address, i), nil)
		require.NoError(t, err)
		req.Header = header("other")
		req.Close = true
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}

	for name, conn := range conns {
		require.NoError(t, conn.WriteMessage(fhws.TextMessage, []byte("describe")))
		_, message, err := conn.ReadMessage()
		require.NoError(t, err)
		assert.Equal(t, fmt.Sprintf(
			"token-%[1]s %[1]s %[1]s %[1]s %[1]s 127.0.0.1 trace-%[1]s trace-%[1]s GET /ws/%[1]s <nil>", name,
		), string(message))
	}
}

func TestWSMessageLimit(t *testing.T) {
	address, _ := newWSResolver(t, 1024, fs.WS("/ws", func(c fs.Context, _ any) (any, error) {
		for {
			_, message, err := c.WSClient().Read()
			if err != nil {
				return nil, nil
			}
			if err := c.WSClient().Write(message); err != nil {
				return nil, err
			}
		}
	}))
	conn := openWS(t, "ws://"+address+"/ws", nil)

	require.NoError(t, conn.WriteMessage(fhws.TextMessage, make([]byte, 1024)))
	_, message, err := conn.ReadMessage()
	require.NoError(t, err)
	assert.Len(t, message, 1024)

	require.NoError(t, conn.WriteMessage(fhws.TextMessage, make([]byte, 1025)))
	_, _, err = conn.ReadMessage()
	assert.True(t, fhws.IsCloseError(err, fhws.CloseMessageTooBig), "%v", err)
}

func TestWSPanic(t *testing.T) {
	address, mockLogger := newWSResolver(t, 0, fs.WS("/ws", func(c fs.Context, _ any) (any, error) {
		panic("secret reason")
	}))
	_, message, err := openWS(t, "ws://"+address+"/ws", nil).ReadMessage()
	assert.True(t, fhws.IsCloseError(err, fhws.CloseInternalServerErr), "%v", err)
	assert.Empty(t, message)
	assert.NotContains(t, err.Error(), "secret")
	assert.Contains(t, fmt.Sprint(mockLogger.Messages), "secret reason")
}

// A reason that does not fit into a close frame must not keep the connection open.
func TestWSCloseWithLongReason(t *testing.T) {
	address, _ := newWSResolver(t, 0, fs.WS("/ws", func(c fs.Context, _ any) (any, error) {
		return nil, c.WSClient().Close(strings.Repeat("é", 200))
	}))
	_, _, err := openWS(t, "ws://"+address+"/ws", nil).ReadMessage()
	var closeErr *fhws.CloseError
	require.ErrorAs(t, err, &closeErr)
	assert.Equal(t, strings.Repeat("é", 61), closeErr.Text)
}
