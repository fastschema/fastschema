package fastschema_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/golang-jwt/jwt/v4"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	healthOK          = `{"status":"ok"}`
	healthUnavailable = `{"status":"unavailable"}`
)

// testClient is a client that the app gets in its config.
type testClient struct {
	db.Client

	noDB    atomic.Bool // DB returns nil
	answer  atomic.Pointer[func() error]
	queries atomic.Int64
}

func (c *testClient) DB() *sql.DB {
	if c.noDB.Load() {
		return nil
	}
	return c.Client.DB()
}

func (c *testClient) Query(ctx context.Context, query string, args ...any) ([]*entity.Entity, error) {
	c.queries.Add(1)
	if answer := c.answer.Load(); answer != nil {
		return nil, (*answer)()
	}
	return c.Client.Query(ctx, query, args...)
}

func newTestClient(t *testing.T) *testClient {
	t.Helper()
	sb, err := schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...)
	require.NoError(t, err)
	client, err := entdbadapter.NewTestClient(t.TempDir(), sb)
	require.NoError(t, err)
	return &testClient{Client: client}
}

// healthLog keeps the reasons why the app is not ready. Other errors can be logged at
// the same time, because the cleanup starts with the app.
type healthLog struct {
	*logger.MockLogger

	mu      sync.Mutex
	reasons []string
}

func (l *healthLog) Errorf(message string, params ...any) {
	if strings.HasPrefix(message, "the app is not ready") {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.reasons = append(l.reasons, fmt.Sprintf(message, params...))
	}
}

type healthApp struct {
	*fastschema.App

	t       *testing.T
	log     *healthLog
	handler http.HandlerFunc
}

func newHealthApp(t *testing.T, config *fs.Config, prepare ...func(*fastschema.App)) *healthApp {
	t.Helper()
	clearEnvs(t)
	log := &healthLog{MockLogger: logger.CreateMockLogger(true)}
	config.Dir, config.HideResourcesInfo, config.Logger = t.TempDir(), true, log
	app, err := fastschema.New(config)
	require.NoError(t, err)
	t.Cleanup(func() { _ = app.Shutdown() })
	for _, f := range prepare {
		f(app)
	}
	handler, err := app.HTTPAdaptor()
	require.NoError(t, err)
	return &healthApp{App: app, t: t, log: log, handler: handler}
}

func (a *healthApp) get(path string, headers ...string) (int, string) {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	recorder := httptest.NewRecorder()
	a.handler(recorder, req)
	return recorder.Code, recorder.Body.String()
}

func (a *healthApp) expect(path string, status int, body string) {
	a.t.Helper()
	gotStatus, gotBody := a.get(path)
	assert.Equal(a.t, status, gotStatus, path)
	assert.Equal(a.t, body, gotBody, path)
}

func TestHealthEndpoints(t *testing.T) {
	// The app has no roles before it is set up, so nothing is permitted to guests.
	app := newHealthApp(t, &fs.Config{})
	app.expect("/health/live", 200, healthOK)
	app.expect("/health/ready", 200, healthOK)

	require.NoError(t, app.Shutdown())
	app.expect("/health/live", 200, healthOK)
	app.expect("/health/ready", 503, healthUnavailable)
	assert.Empty(t, app.log.reasons, "a shutdown is not a failure")
}

func TestHealthWithoutDatabase(t *testing.T) {
	app := newHealthApp(t, &fs.Config{})
	require.NoError(t, app.DB().DB().Close())

	for range 5 {
		app.expect("/health/live", 200, healthOK)
		app.expect("/health/ready", 503, healthUnavailable)
	}
	require.Len(t, app.log.reasons, 1)
	assert.Contains(t, app.log.reasons[0], "database is closed")
}

// The driver of SQLite does not look at the file for a ping.
func TestHealthWithBrokenSQLiteFile(t *testing.T) {
	clearEnvs(t)
	name := filepath.Join(t.TempDir(), "app.db")
	app := newHealthApp(t, &fs.Config{DBConfig: &db.Config{
		Driver: "sqlite", Name: name, SQLiteJournalMode: "delete",
	}})
	app.expect("/health/ready", 200, healthOK)

	info, err := os.Stat(name)
	require.NoError(t, err)
	garbage := bytes.Repeat([]byte("x"), int(info.Size()))
	require.Eventually(t, func() bool {
		// The cleanup starts with the app. If it is just writing, it puts a good first page
		// back when it commits, so once is not always enough.
		if !assert.NoError(t, os.WriteFile(name, garbage, 0o600)) {
			return false
		}
		status, _ := app.get("/health/ready")
		return status == 503
	}, 5*time.Second, 100*time.Millisecond)
	assert.NoError(t, app.DB().DB().PingContext(context.Background()), "a ping does not notice it")
}

// Anybody can send a token that has to be looked up in the database.
func TestHealthLiveDoesNotCheckTokens(t *testing.T) {
	app := newHealthApp(t, &fs.Config{AppKey: strings.Repeat("k", 32)})
	user := &fs.User{ID: uuid.New(), Username: "user", Active: true}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, &fs.UserJwtClaims{
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
		User:             user,
	}).SignedString([]byte(app.Key()))
	require.NoError(t, err)
	require.NoError(t, app.DB().DB().Close())

	status, _ := app.get("/api/config/brand", "Authorization", "Bearer "+token)
	require.Equal(t, 500, status, "the token must need the database")
	status, body := app.get("/health/live", "Authorization", "Bearer "+token)
	assert.Equal(t, 200, status)
	assert.Equal(t, healthOK, body)
}

func TestHealthWithCustomClient(t *testing.T) {
	t.Run("with a database", func(t *testing.T) {
		app := newHealthApp(t, &fs.Config{DB: newTestClient(t)})
		app.expect("/health/ready", 200, healthOK)
	})

	t.Run("without a database", func(t *testing.T) {
		client := newTestClient(t)
		app := newHealthApp(t, &fs.Config{DB: client})
		client.noDB.Store(true)
		app.expect("/health/ready", 200, healthOK)
		assert.Positive(t, client.queries.Load())

		fail := func() error { return errors.New("secret-host refused the connection") }
		client.answer.Store(&fail)
		require.Eventually(t, func() bool {
			status, body := app.get("/health/ready")
			return status == 503 && body == healthUnavailable
		}, 5*time.Second, 100*time.Millisecond)
		require.Len(t, app.log.reasons, 1)
		assert.Contains(t, app.log.reasons[0], "secret-host")
	})
}

func TestHealthDuringReload(t *testing.T) {
	app := newHealthApp(t, &fs.Config{})
	done := make(chan struct{})
	var probes sync.WaitGroup
	for range 4 {
		probes.Go(func() {
			for {
				status, body := app.get("/health/ready")
				assert.Equal(t, 200, status)
				assert.Equal(t, healthOK, body)
				select {
				case <-done:
					return
				default:
				}
			}
		})
	}
	for range 10 {
		assert.NoError(t, app.Reload(context.Background(), nil))
	}
	close(done)
	probes.Wait()
}

func TestHealthAfterReloadOfHungClient(t *testing.T) {
	client := newTestClient(t)
	app := newHealthApp(t, &fs.Config{DB: client, DBConfig: client.Config()})
	end := make(chan struct{})
	defer close(end)
	hang := func() error {
		<-end
		return nil
	}
	client.answer.Store(&hang)
	client.noDB.Store(true)
	app.expect("/health/ready", 503, healthUnavailable)

	require.NoError(t, app.Reload(context.Background(), nil))
	app.expect("/health/ready", 200, healthOK)
}

func TestHealthSharesTheCheck(t *testing.T) {
	client := newTestClient(t)
	app := newHealthApp(t, &fs.Config{DB: client})
	client.noDB.Store(true)

	start := time.Now()
	var probes sync.WaitGroup
	for range 200 {
		probes.Go(func() {
			status, _ := app.get("/health/ready")
			assert.Equal(t, 200, status)
		})
	}
	probes.Wait()
	assert.LessOrEqual(t, client.queries.Load(), 1+int64(time.Since(start)/time.Second))
}

func TestHealthRoutesOfTheApp(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, utils.MkDirs(filepath.Join(dir, "health")))
	utils.WriteFile(filepath.Join(dir, "health", "ready"), "file")
	app := newHealthApp(t, &fs.Config{StorageConfig: &fs.StorageConfig{Disks: []*fs.DiskConfig{{
		Name: "public", Driver: "local", PublicPath: "/", Root: dir,
	}}}}, func(app *fastschema.App) {
		app.Resources().Group("health").Add(fs.Get("live", func(fs.Context, any) (string, error) {
			return "app", nil
		}, &fs.Meta{Public: true}))
	})
	app.expect("/health/live", 200, `{"data":"app"}`)
	app.expect("/health/ready", 200, "file")
}

// Roles are edited with the list of resources, and there is nothing to permit.
func TestHealthIsNotAResource(t *testing.T) {
	app := newHealthApp(t, &fs.Config{})
	resources, err := json.Marshal(app.ResourcesList())
	require.NoError(t, err)
	assert.NotContains(t, string(resources), "health")
	spec, err := app.CreateOpenAPISpec()
	require.NoError(t, err)
	assert.NotContains(t, string(spec), "health")
}

func TestHealthOfRunningServer(t *testing.T) {
	app := startApp(t, &fs.Config{}, time.Second)
	for path, method := range map[string]string{"live": http.MethodGet, "ready": http.MethodHead} {
		req, err := http.NewRequest(method, "http://"+app.address+"/health/"+path, nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, 200, resp.StatusCode)
		assert.Equal(t, utils.If(method == http.MethodGet, healthOK, ""), string(body))
	}
	require.NoError(t, app.Shutdown())
	require.NoError(t, <-app.stopped)
}
