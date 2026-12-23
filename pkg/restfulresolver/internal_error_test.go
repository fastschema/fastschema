package restfulresolver_test

import (
	"bytes"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sqliteError has the methods of the error of the SQLite driver.
type sqliteError struct{}

func (sqliteError) Error() string { return "sqlite3: no such column: secret" }
func (sqliteError) SQL() string   { return "secret" }

func TestDatabaseErrorsAreNotPublic(t *testing.T) {
	var handlerErr error
	resources := fs.NewResourcesManager()
	resources.Middlewares = append(resources.Middlewares, func(c fs.Context) error {
		if c.Header("X-Fail") == "middleware" {
			return handlerErr
		}
		return c.Next()
	})
	resources.Hooks = func() *fs.Hooks {
		return &fs.Hooks{PreResolve: []fs.Middleware{func(c fs.Context) error {
			if c.Header("X-Fail") == "hook" {
				return handlerErr
			}
			return nil
		}}}
	}
	resources.Add(fs.Get("fail", func(fs.Context, any) (any, error) { return nil, handlerErr }))
	mockLogger := logger.CreateMockLogger(true)
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources, Logger: mockLogger,
	}).Server()

	for _, tt := range []struct {
		name    string
		err     error
		status  int
		message string
	}{
		{"mysql", &mysql.MySQLError{Number: 1054, Message: "secret"}, 500, "Internal Server Error"},
		{"postgres", fmt.Errorf("query: %w", &pgconn.PgError{Code: "42703", Message: "secret"}), 500, "Internal Server Error"},
		{"sqlite", errors.InternalServerError().Wrap(sqliteError{}), 500, "Internal Server Error"},
		{"file", errors.InternalServerError().Wrap(&os.PathError{Op: "open", Path: "secret", Err: os.ErrNotExist}), 500, "Internal Server Error"},
		{"mysql duplicate", errors.BadRequest().Wrap(&mysql.MySQLError{Number: 1062, Message: "secret"}), 400, "A record with the same value already exists"},
		{"postgres null", errors.BadRequest().Wrap(&pgconn.PgError{Message: "secret violates not-null constraint"}), 400, "A required field has no value"},
		{"sqlite column", errors.BadRequest().Wrap(sqliteError{}), 400, "The database does not accept the request"},
		{"other error", stderrors.New("100% wrong"), 500, "100% wrong"},
		{"error with status", errors.InternalServerError("no disk"), 500, "no disk"},
		{"client error", errors.BadRequest("a 5% discount"), 400, "a 5% discount"},
	} {
		for _, source := range []string{"handler", "hook", "middleware"} {
			mockLogger.Messages, handlerErr = nil, tt.err
			req := httptest.NewRequest(http.MethodGet, "/fail", nil)
			req.Header.Set("X-Fail", source)
			resp, err := server.Test(req, -1)
			require.NoError(t, err)
			var result struct{ Error *errors.Error }
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&result))
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, tt.status, resp.StatusCode, tt.name)
			assert.Equal(t, tt.message, result.Error.Message, "%s in the %s", tt.name, source)
			if tt.status == 500 || tt.err.Error() != "[400] "+tt.message {
				assert.Contains(t, fmt.Sprint(mockLogger.Messages), tt.err.Error(), "the log needs the reason")
			}
		}
	}
}

func TestPanicIsLoggedAsRequest(t *testing.T) {
	resources := fs.NewResourcesManager()
	resources.Add(fs.Get("panic", func(fs.Context, any) (any, error) { panic("secret") }))
	mockLogger := logger.CreateMockLogger(true)
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources, Logger: mockLogger,
	}).Server()
	resp, err := server.Test(httptest.NewRequest(http.MethodGet, "/panic", nil), -1)
	require.NoError(t, err)
	defer closeResponse(t, resp)
	assert.Equal(t, 500, resp.StatusCode)
	assert.NotContains(t, utils.Must(utils.ReadCloserToString(resp.Body)), "secret")
	logs := requestLogs(mockLogger)
	require.Len(t, logs, 1)
	assert.Equal(t, 500, logs[0]["status"])
}

func TestHTTPResponseStatusAndHeaders(t *testing.T) {
	resources := fs.NewResourcesManager()
	header := http.Header{"Set-Cookie": {"a=1", "b=2"}, "Content-Type": {"text/csv"}}
	file := tempDir(t) + "/file.csv"
	utils.WriteFile(file, "a,b")
	for name, response := range map[string]*fs.HTTPResponse{
		"body":   {Body: []byte("a,b")},
		"stream": {Stream: bytes.NewBufferString("a,b")},
		"file":   {File: file},
	} {
		response.StatusCode, response.Header = http.StatusCreated, header
		resources.Add(fs.Get(name, func(fs.Context, any) (*fs.HTTPResponse, error) { return response, nil }))
	}
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources, Logger: logger.CreateMockLogger(true),
	}).Server()

	for _, name := range []string{"body", "stream", "file"} {
		resp, err := server.Test(httptest.NewRequest(http.MethodGet, "/"+name, nil), -1)
		require.NoError(t, err)
		assert.Equal(t, http.StatusCreated, resp.StatusCode, name)
		assert.Equal(t, "text/csv", resp.Header.Get("Content-Type"), name)
		cookies := map[string]string{}
		for _, cookie := range resp.Cookies() {
			cookies[cookie.Name] = cookie.Value
		}
		delete(cookies, "UUID")
		assert.Equal(t, map[string]string{"a": "1", "b": "2"}, cookies, name)
		assert.Equal(t, "a,b", utils.Must(utils.ReadCloserToString(resp.Body)), name)
	}
}
