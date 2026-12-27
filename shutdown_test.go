package fastschema_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fasthttp/websocket"
	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type runningApp struct {
	*fastschema.App

	address string
	// entered receives a value when the slow handler starts.
	entered chan struct{}
	// stopped receives the result of Start.
	stopped  chan error
	finished atomic.Bool
}

// startApp starts an app whose slow handler uses the database at the end.
func startApp(t *testing.T, config *fs.Config, delay time.Duration) *runningApp {
	t.Helper()
	return startAppUntil(t, config, func() { time.Sleep(delay) })
}

// startAppUntil starts an app whose slow handler waits first.
func startAppUntil(t *testing.T, config *fs.Config, wait func()) *runningApp {
	t.Helper()
	clearEnvs(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, listener.Close())

	config.HideResourcesInfo, config.Dir, config.Port = true, t.TempDir(), port
	app := &runningApp{
		App:     utils.Must(fastschema.New(config)),
		address: "127.0.0.1:" + port,
		entered: make(chan struct{}, 1),
		stopped: make(chan error, 1),
	}
	app.AddResource(fs.Get("slow", func(c fs.Context, _ any) (int, error) {
		app.entered <- struct{}{}
		wait()
		count, err := db.Builder[*fs.Role](app.DB()).Count(c)
		app.finished.Store(err == nil)
		return count, err
	}, &fs.Meta{Public: true}))
	app.AddResource(fs.WS("ws", func(c fs.Context, _ any) (any, error) {
		_, _, err := c.WSClient().Read()
		return nil, err
	}, &fs.Meta{Public: true}))

	go func() { app.stopped <- app.Start() }()
	require.Eventually(t, func() bool {
		conn, err := net.Dial("tcp", app.address)
		if err != nil {
			return false
		}
		return conn.Close() == nil
	}, 30*time.Second, 10*time.Millisecond)
	return app
}

// requestSlow returns the status of the slow handler once it has started.
func (a *runningApp) requestSlow(t *testing.T) <-chan string {
	t.Helper()
	status := make(chan string, 1)
	go func() {
		resp, err := http.Get(fmt.Sprintf("http://%s/slow", a.address))
		if err != nil {
			status <- err.Error()
			return
		}
		_ = resp.Body.Close()
		status <- resp.Status
	}()
	select {
	case <-a.entered:
	case <-time.After(30 * time.Second):
		require.FailNow(t, "the request did not reach the app")
	}
	return status
}

// checkStopped waits until Start returns and checks that nothing was cut off.
func (a *runningApp) checkStopped(t *testing.T, status <-chan string) {
	t.Helper()
	select {
	case err := <-a.stopped:
		assert.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("Start did not return")
	}
	// The process usually exits after Start.
	assert.True(t, a.finished.Load(), "Start returned before the request was finished")
	assert.Equal(t, "200 OK", <-status)
	assert.Error(t, a.DB().DB().PingContext(context.Background()), "the database must be closed")
	_, err := net.Dial("tcp", a.address)
	assert.Error(t, err)
}

func TestShutdownWaitsForRequests(t *testing.T) {
	app := startApp(t, &fs.Config{}, 500*time.Millisecond)

	// Neither idle connections nor websockets keep the app from stopping.
	idle, err := net.Dial("tcp", app.address)
	require.NoError(t, err)
	defer idle.Close()
	ws, _, err := websocket.DefaultDialer.Dial("ws://"+app.address+"/ws", nil)
	require.NoError(t, err)
	defer ws.Close()

	status := app.requestSlow(t)
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- app.Shutdown() }()
	}
	assert.NoError(t, <-results)
	assert.True(t, app.finished.Load(), "Shutdown returned before the request was finished")
	assert.NoError(t, <-results)
	app.checkStopped(t, status)
}

func TestShutdownTimeout(t *testing.T) {
	// The request only ends after the test, so a shutdown that waits for it does not return.
	release := make(chan struct{})
	app := startAppUntil(t, &fs.Config{ShutdownTimeout: 1}, func() { <-release })
	defer close(release)
	app.requestSlow(t)
	start := time.Now()
	shutdown := make(chan error, 1)
	go func() { shutdown <- app.Shutdown() }()
	select {
	case err := <-shutdown:
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(9 * time.Second):
		t.Fatal("the shutdown takes as long as with the default of 10 seconds")
	}
	assert.GreaterOrEqual(t, time.Since(start), time.Second)
	assert.False(t, app.finished.Load())
	assert.Error(t, app.DB().DB().PingContext(context.Background()), "the database must be closed")
	assert.ErrorIs(t, <-app.stopped, context.DeadlineExceeded)
}

// Windows does not remove a file that is still open.
func TestShutdownClosesTheLogFile(t *testing.T) {
	clearEnvs(t)
	dir := t.TempDir()
	app, err := fastschema.New(&fs.Config{HideResourcesInfo: true, Dir: dir})
	require.NoError(t, err)
	require.NoError(t, app.Shutdown())
	assert.NoError(t, os.Remove(filepath.Join(dir, "data", "logs", "app.log")))
}
