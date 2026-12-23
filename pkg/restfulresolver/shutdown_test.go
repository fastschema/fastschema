package restfulresolver_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/gofiber/fiber/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func receive[T any](t *testing.T, values <-chan T) (value T) {
	t.Helper()
	select {
	case value = <-values:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "nothing received in time")
	}
	return value
}

func TestShutdownConnections(t *testing.T) {
	canceled := make(chan error, 1)
	started := make(chan struct{})
	resources := fs.NewResourcesManager()
	resources.Add(fs.Post("echo", func(c fs.Context, _ any) (any, error) {
		return "ok", nil
	}, &fs.Meta{Public: true}))
	resources.Add(fs.Get("hang", func(c fs.Context, _ any) (any, error) {
		assert.NoError(t, c.Err())
		close(started)
		<-c.Done()
		canceled <- c.Err()
		return nil, nil
	}, &fs.Meta{Public: true}))
	require.NoError(t, resources.Init())
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources,
		Logger:          logger.CreateMockLogger(),
	})

	addresses := make(chan string, 1)
	server.Server().Hooks().OnListen(func(data fiber.ListenData) error {
		addresses <- net.JoinHostPort(data.Host, data.Port)
		return nil
	})
	go func() { _ = server.Start("127.0.0.1:0") }()
	address := receive(t, addresses)
	dial := func(data string) net.Conn {
		conn, err := net.Dial("tcp", address)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })
		require.NoError(t, conn.SetDeadline(time.Now().Add(10*time.Second)))
		_, err = conn.Write([]byte(data))
		require.NoError(t, err)
		return conn
	}
	head := "POST /echo HTTP/1.1\r\nHost: localhost\r\nContent-Length: 4\r\n\r\n"
	unused, upload := dial(""), dial(head+"12")
	dial("GET /hang HTTP/1.1\r\nHost: localhost\r\n\r\n")
	receive(t, started)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	shutdown := make(chan error, 1)
	go func() { shutdown <- server.ShutdownWithContext(ctx) }()

	// A connection without a request is closed.
	require.NoError(t, unused.SetReadDeadline(time.Now().Add(1500*time.Millisecond)))
	_, err := unused.Read(make([]byte, 1))
	assert.ErrorIs(t, err, io.EOF)

	// A request that is still being sent is not cut off.
	_, err = upload.Write([]byte("34"))
	require.NoError(t, err)
	response, err := io.ReadAll(upload)
	require.NoError(t, err)
	assert.Contains(t, string(response), "200 OK")
	assert.Contains(t, string(response), "Connection: close")

	// Running requests are canceled only when the time is up.
	assert.Empty(t, canceled)
	assert.ErrorIs(t, receive(t, shutdown), context.DeadlineExceeded)
	assert.ErrorIs(t, receive(t, canceled), context.Canceled)
}

// A request that reached a handler must get its response, also if the server
// shuts down at the moment the request arrives.
func TestShutdownAnswersHandledRequests(t *testing.T) {
	for range 40 {
		var handled, answered atomic.Int64
		resources := fs.NewResourcesManager()
		resources.Add(fs.Get("count", func(c fs.Context, _ any) (any, error) {
			handled.Add(1)
			return "ok", nil
		}, &fs.Meta{Public: true}))
		require.NoError(t, resources.Init())
		resolver := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
			ResourceManager: resources,
			Logger:          logger.CreateMockLogger(true),
		})
		address, stopped := listen(t, resolver.Server())

		var clients sync.WaitGroup
		for range 20 {
			conn, err := net.Dial("tcp", address)
			require.NoError(t, err)
			clients.Add(1)
			go func() {
				defer clients.Done()
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
				reader := bufio.NewReader(conn)
				for {
					if _, err := conn.Write([]byte("GET /count HTTP/1.1\r\nHost: localhost\r\n\r\n")); err != nil {
						return
					}
					resp, err := http.ReadResponse(reader, nil)
					if err != nil {
						assert.NotErrorIs(t, err, os.ErrDeadlineExceeded, "the connection stays open")
						return
					}
					if _, err := io.Copy(io.Discard, resp.Body); err != nil {
						return
					}
					answered.Add(1)
				}
			}()
		}

		time.Sleep(20 * time.Millisecond)
		started := time.Now()
		require.NoError(t, resolver.Shutdown())
		assert.Less(t, time.Since(started), 2*time.Second)
		require.NoError(t, <-stopped)
		clients.Wait()
		assert.Equal(t, handled.Load(), answered.Load())
	}
}
