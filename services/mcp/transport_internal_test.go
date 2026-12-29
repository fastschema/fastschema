package mcpservice

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type brokenApp struct{}

func (brokenApp) SchemaBuilder() *schema.Builder { panic("inside of the app") }

type noPermissions struct{}

func (noPermissions) UserMayUse(*fs.User, string) (allowed, conditional bool) { return false, false }

func newTestService() *MCPService {
	s := New(brokenApp{}, noPermissions{})
	s.Configure(Options{APIPath: "/api"})

	return s
}

func newRequest(method, params string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(
		fmt.Sprintf(`{"jsonrpc":"2.0","id":7,"method":%q,"params":%s}`, method, params),
	))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Mcp-Protocol-Version", "2025-11-25")

	return request
}

// The SDK runs the methods in its own goroutines, where a panic would end the process.
func TestPanicInAGoroutineOfTheSDK(t *testing.T) {
	s, log := newTestService(), logger.CreateMockLogger(true)
	ctx := context.WithValue(t.Context(), callKey{}, &call{user: &fs.User{}, logger: log})
	for method, params := range map[string]string{"tools/list": `{}`, "tools/call": `{"name":"list_schemas"}`} {
		response := &recorder{header: http.Header{}}
		s.handler.ServeHTTP(response, newRequest(method, params).WithContext(ctx))
		assert.JSONEq(t, `{"jsonrpc":"2.0","id":7,"error":{"code":-32603,"message":"Internal Server Error"}}`, response.body.String())
	}
	require.Len(t, log.All(), 2)
	assert.Contains(t, log.All()[0].String(), "inside of the app")
}

// Serve does not rely on the guard alone, and not on the user alone.
func TestServeNeedsTheGuardAndAKey(t *testing.T) {
	key := fs.NewAPIKeyUser(uuid.New(), "abc", uuid.New(), nil)
	for name, tt := range map[string]struct {
		user    *fs.User
		guarded any
		status  int
	}{
		"key":              {key, true, 200},
		"key, no guard":    {key, nil, 401},
		"user":             {&fs.User{ID: uuid.New(), Active: true}, true, 401},
		"root":             {&fs.User{ID: uuid.New(), Active: true, Roles: []*fs.Role{{Root: true}}}, true, 401},
		"nobody":           {nil, true, 401},
		"nobody, no guard": {nil, nil, 401},
	} {
		t.Run(name, func(t *testing.T) {
			resources := fs.NewResourcesManager()
			resources.Middlewares = append(resources.Middlewares, func(c fs.Context) error {
				c.Local("user", tt.user)
				if tt.guarded != nil {
					c.Local(localGuarded, tt.guarded)
				}
				return c.Next()
			})
			newTestService().CreateResource(resources.Group("api"))
			require.NoError(t, resources.Init())
			server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
				ResourceManager: resources, Logger: logger.CreateMockLogger(true),
			}).Server()
			response, err := server.Test(newRequest("ping", "{}"))
			require.NoError(t, err)
			defer func() { assert.NoError(t, response.Body.Close()) }()
			assert.Equal(t, tt.status, response.StatusCode, string(utils.Must(io.ReadAll(response.Body))))
		})
	}
}
