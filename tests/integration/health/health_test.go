package health

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type createClient func(*testing.T, h.DBConfig, *schema.Builder, string) h.DBClient

func TestMySQL(t *testing.T) {
	for _, config := range h.MysqlConfigs {
		t.Run(config.Name, func(t *testing.T) { testOutage(t, config, h.NewMySQLClient) })
	}
}

func TestPostgres(t *testing.T) {
	for _, config := range h.PostgresConfigs {
		t.Run(config.Name, func(t *testing.T) { testOutage(t, config, h.NewPostgresClient) })
	}
}

// proxy stands between the app and the database. While it is frozen, connections stay
// open and nobody answers, like behind a broken network.
type proxy struct {
	net.Listener

	target string
	frozen atomic.Bool
}

func startProxy(t *testing.T, target string) *proxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	p := &proxy{Listener: listener, target: target}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go p.serve(conn)
		}
	}()
	return p
}

func (p *proxy) serve(conn net.Conn) {
	server, err := net.Dial("tcp", p.target)
	if err != nil {
		_ = conn.Close()
		return
	}
	go p.copy(server, conn)
	p.copy(conn, server)
}

func (p *proxy) copy(to, from net.Conn) {
	defer to.Close()
	defer from.Close()
	buffer := make([]byte, 32*1024)
	for {
		n, err := from.Read(buffer)
		for p.frozen.Load() {
			time.Sleep(10 * time.Millisecond)
		}
		if n > 0 {
			if _, err := to.Write(buffer[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func testOutage(t *testing.T, config h.DBConfig, create createClient) {
	sb := u.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...))
	dbConfig := create(t, config, sb, t.TempDir()).C.Config().Clone()
	dbConfig.MigrationDir = ""
	proxy := startProxy(t, net.JoinHostPort(dbConfig.Host, strconv.Itoa(config.Port)))
	host, port, err := net.SplitHostPort(proxy.Addr().String())
	require.NoError(t, err)
	dbConfig.Host, dbConfig.Port = host, port

	app, err := fastschema.New(&fs.Config{
		Dir: t.TempDir(), HideResourcesInfo: true, Logger: logger.CreateMockLogger(true), DBConfig: dbConfig,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		proxy.frozen.Store(false)
		assert.NoError(t, app.Shutdown())
	})
	handler, err := app.HTTPAdaptor()
	require.NoError(t, err)
	get := func(path string) (int, string) {
		recorder := httptest.NewRecorder()
		handler(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		return recorder.Code, strings.TrimSpace(string(u.Must(io.ReadAll(recorder.Body))))
	}
	becomes := func(status int) {
		t.Helper()
		require.Eventually(t, func() bool {
			got, _ := get("/health/ready")
			return got == status
		}, 20*time.Second, 200*time.Millisecond)
	}
	becomes(http.StatusOK)

	proxy.frozen.Store(true)
	time.Sleep(1100 * time.Millisecond) // The last result is not used again after a second.
	var probes sync.WaitGroup
	for range 100 {
		probes.Go(func() {
			start := time.Now()
			status, body := get("/health/ready")
			assert.Equal(t, http.StatusServiceUnavailable, status)
			assert.Equal(t, `{"status":"unavailable"}`, body)
			assert.Less(t, time.Since(start), 4*time.Second)
		})
	}
	time.Sleep(500 * time.Millisecond)
	assert.Less(t, app.DB().DB().Stats().InUse, 5, "the probes must leave the connections to the app")
	start := time.Now()
	status, _ := get("/health/live")
	assert.Equal(t, http.StatusOK, status)
	assert.Less(t, time.Since(start), time.Second)
	probes.Wait()

	proxy.frozen.Store(false)
	becomes(http.StatusOK)
}
