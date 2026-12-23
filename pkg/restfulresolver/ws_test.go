package restfulresolver_test

import (
	"fmt"
	"net"
	"net/http/httptest"
	"testing"

	fhws "github.com/fasthttp/websocket"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/gofiber/contrib/websocket"
	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sync"
	"time"
)

func TestNewWSClient(t *testing.T) {
	conn := &websocket.Conn{}
	client := restfulresolver.NewWSClient(conn)
	assert.NotNil(t, client)
}

var adminUser = &fs.User{
	ID:       uuid.MustParse("00000000-0000-0000-0000-000000000001"),
	Username: "adminuser",
	Active:   true,
	Roles:    []*fs.Role{fs.RoleAdmin},
	RoleIDs:  []uuid.UUID{uuid.MustParse("00000000-0000-0000-0000-000000000001")},
}

func createTestApp(t *testing.T, wsResources []*fs.Resource, getHooks func() *fs.Hooks) (*restfulresolver.Server, string) {
	server := restfulresolver.New(restfulresolver.Config{
		Logger: logger.CreateMockLogger(),
	})

	server.Use(
		func(c *restfulresolver.Context) error {
			if c.Arg("nouser") == "" {
				c.Local("user", adminUser)
			}
			return c.Next()
		},
	)

	api := server.Group("api", nil)
	restfulresolver.RegisterResourceRoutes(wsResources, api, getHooks)

	address, _ := listen(t, server)

	return server, address
}

// listen starts the server on a free port and returns its address, and a channel
// that receives the result of Listen.
func listen(t *testing.T, server *restfulresolver.Server) (string, <-chan error) {
	t.Helper()
	address := make(chan string, 1)
	// The hook runs when the port is open.
	server.Hooks().OnListen(func(data fiber.ListenData) error {
		address <- net.JoinHostPort(data.Host, data.Port)
		return nil
	})

	stopped := make(chan error, 1)
	go func() { stopped <- server.Listen("127.0.0.1:0") }()

	select {
	case address := <-address:
		return address, stopped
	case err := <-stopped:
		require.FailNow(t, "the server did not start", "%v", err)
		return "", nil
	}
}

func TestWSClient(t *testing.T) {
	wsResources := []*fs.Resource{
		fs.WS("/realtime", func(c fs.Context, _ any) (any, error) {
			assert.NotNil(t, c.WSClient())
			assert.NotNil(t, c.WSClient().ID())

			if c.Arg("nouser") == "" {
				assert.Equal(t, c.User().Username, "adminuser")
			} else {
				assert.Nil(t, c.User())
			}

			assert.NotNil(t, c.Logger())

			return nil, nil
		}),
		fs.WS("/realtime/close", func(c fs.Context, _ any) (any, error) {
			client := c.WSClient()
			assert.True(t, client.IsCloseNormal(&fhws.CloseError{Code: 1000, Text: "test close"}))
			assert.True(t, client.IsCloseNormal(&fhws.CloseError{Code: 1001, Text: "test close"}))
			assert.False(t, client.IsCloseNormal(&fhws.CloseError{Code: 1006, Text: "test close"}))

			err := c.WSClient().Close("test close")
			assert.NoError(t, err)

			assert.Error(t, client.Close("test close"))

			return nil, nil
		}),
		fs.WS("/realtime/message/:name", func(c fs.Context, _ any) (any, error) {
			client := c.WSClient()
			argParam := c.Arg("name")
			argQuery := c.Arg("message")
			argDefault := c.Arg("default", "hi")
			argNonExist := c.Arg("nonexist")
			argInt1 := c.ArgInt("num1")
			argInt2 := c.ArgInt("num2")
			argInt3 := c.ArgInt("num3", 10)
			argInt := fmt.Sprintf("%d-%d-%d", argInt1, argInt2, argInt3)

			assert.NotNil(t, c.TraceID())

			for {
				_, msg, err := client.Read()
				if err != nil {
					break
				}

				msg = append(msg, []byte(" "+argParam+" "+argQuery+" "+argDefault+argNonExist+" "+argInt)...)
				if err = client.Write(msg, fs.WSMessageText); err != nil {
					break
				}
			}

			return nil, nil
		}),
	}

	server, address := createTestApp(t, wsResources, nil)
	defer func() {
		assert.NoError(t, server.Shutdown())
	}()

	req := httptest.NewRequest("GET", "http://"+address+"/api/realtime", nil)
	resp, err := server.Test(req)
	assert.NoError(t, err)
	defer resp.Body.Close()
	assert.Contains(t, resp.Status, "Upgrade Required")

	header := map[string][]string{}

	// Connect to websocket
	conn, resp, err := fhws.DefaultDialer.Dial("ws://"+address+"/api/realtime", header)
	defer resp.Body.Close()
	defer conn.Close()
	assert.NoError(t, err)
	assert.Equal(t, 101, resp.StatusCode)
	assert.Equal(t, "websocket", resp.Header.Get("Upgrade"))

	// Context has no user
	conn, resp, err = fhws.DefaultDialer.Dial("ws://"+address+"/api/realtime?nouser=true", header)
	defer resp.Body.Close()
	defer conn.Close()
	assert.NoError(t, err)

	// Server send close message
	conn, resp, err = fhws.DefaultDialer.Dial("ws://"+address+"/api/realtime/close", header)
	defer resp.Body.Close()
	defer conn.Close()
	assert.NoError(t, err)
	assert.Equal(t, 101, resp.StatusCode)
	assert.Equal(t, "websocket", resp.Header.Get("Upgrade"))

	// Server send message
	wsURL := "ws://" + address + "/api/realtime/message/john?message=hello&num1=5&num2=invalid"
	conn, resp, err = fhws.DefaultDialer.Dial(wsURL, header)
	defer resp.Body.Close()
	defer conn.Close()
	assert.NoError(t, err)
	assert.NoError(t, conn.WriteMessage(fhws.TextMessage, []byte("test message")))
	_, p, err := conn.ReadMessage()
	assert.NoError(t, err)
	assert.Equal(t, "test message john hello hi 5-0-10", string(p))

	// Client close
	conn, resp, err = fhws.DefaultDialer.Dial("ws://"+address+"/api/realtime/close", header)
	assert.NoError(t, err)
	defer resp.Body.Close()
	assert.NoError(t, conn.Close())
}

func TestWSHooksError(t *testing.T) {
	wsResources := []*fs.Resource{
		fs.WS("/realtime", func(c fs.Context, _ any) (any, error) {
			return nil, nil
		}),
	}

	getHooks := func() *fs.Hooks {
		return &fs.Hooks{
			PreResolve: []fs.Middleware{
				func(c fs.Context) error {
					return fmt.Errorf("test error")
				},
			},
		}
	}

	server, address := createTestApp(t, wsResources, getHooks)
	defer func() {
		assert.NoError(t, server.Shutdown())
	}()

	conn, resp, err := fhws.DefaultDialer.Dial("ws://"+address+"/api/realtime", nil)
	defer resp.Body.Close()
	defer conn.Close()
	assert.NoError(t, err)

	for {
		_, _, err := conn.ReadMessage()
		assert.Contains(t, err.Error(), "test error")
		break
	}
}

func TestWSHooksSuccess(t *testing.T) {
	wsResources := []*fs.Resource{
		fs.WS("/realtime", func(c fs.Context, _ any) (any, error) {
			assert.NotNil(t, c.User())
			return nil, nil
		}),
	}

	getHooks := func() *fs.Hooks {
		return &fs.Hooks{
			PreResolve: []fs.Middleware{
				func(c fs.Context) error {
					c.Local("user", adminUser)
					return nil
				},
			},
		}
	}

	server, address := createTestApp(t, wsResources, getHooks)
	defer func() {
		assert.NoError(t, server.Shutdown())
	}()

	conn, resp, err := fhws.DefaultDialer.Dial("ws://"+address+"/api/realtime", nil)
	defer resp.Body.Close()
	defer conn.Close()
	assert.NoError(t, err)
}

// TestWSHandlerError tests the handler error path in WSResourceHandler
func TestWSHandlerError(t *testing.T) {
	wsResources := []*fs.Resource{
		fs.WS("/realtime/error", func(c fs.Context, _ any) (any, error) {
			return nil, fmt.Errorf("handler error")
		}),
	}

	server, address := createTestApp(t, wsResources, nil)
	defer func() {
		assert.NoError(t, server.Shutdown())
	}()

	conn, resp, err := fhws.DefaultDialer.Dial("ws://"+address+"/api/realtime/error", nil)
	assert.NoError(t, err)
	defer resp.Body.Close()
	defer conn.Close()
}

// startWSServer serves handler on /ws and returns the address to dial.
func startWSServer(t *testing.T, handler func(fs.WSClient)) string {
	t.Helper()
	server := restfulresolver.New(restfulresolver.Config{Logger: logger.CreateMockLogger()})
	restfulresolver.RegisterResourceRoutes([]*fs.Resource{
		fs.NewResource("ws", func(c fs.Context, _ any) (any, error) {
			handler(c.WSClient())
			return nil, nil
		}, &fs.Meta{WS: "/ws"}),
	}, server.Group("", nil), nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	go func() { _ = server.Listener(ln) }()
	t.Cleanup(func() { _ = server.Shutdown() })
	return "ws://" + ln.Addr().String() + "/ws"
}

func dialWS(t *testing.T, address string) *fhws.Conn {
	t.Helper()
	conn, resp, err := fhws.DefaultDialer.Dial(address, nil)
	if !assert.NoError(t, err) {
		t.FailNow()
	}
	_ = resp.Body.Close()
	return conn
}

func TestWSClientConcurrentWrites(t *testing.T) {
	const writers, messages = 20, 50
	address := startWSServer(t, func(client fs.WSClient) {
		var wg sync.WaitGroup
		for range writers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range messages {
					assert.NoError(t, client.Write([]byte("message")))
				}
			}()
		}
		wg.Wait()
	})

	conn := dialWS(t, address)
	defer conn.Close()
	for range writers * messages {
		_, message, err := conn.ReadMessage()
		if !assert.NoError(t, err) {
			return
		}
		assert.Equal(t, "message", string(message))
	}
}

// The websocket library reuses its connection objects, so a client that is kept
// after its handler ended could otherwise write to the connection of someone else.
func TestWSClientUnusableAfterHandlerEnds(t *testing.T) {
	const others = 50
	clients := make(chan fs.WSClient, others+1)
	ended := make(chan struct{}, others+1)
	address := startWSServer(t, func(client fs.WSClient) {
		clients <- client
		_, _, _ = client.Read()
		ended <- struct{}{}
	})

	first := dialWS(t, address)
	stale := <-clients
	assert.NoError(t, first.Close())
	<-ended
	time.Sleep(50 * time.Millisecond)

	for range others {
		conn := dialWS(t, address)
		defer conn.Close()
		<-clients
		assert.Error(t, stale.Write([]byte("stale")))
	}
	assert.Error(t, stale.Close())
}
