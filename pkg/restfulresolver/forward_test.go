package restfulresolver_test

import (
	"context"
	"io"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// forwardFrom sends a request to /outer, whose resource calls run.
func forwardFrom(
	t *testing.T,
	run func(c *restfulresolver.Context),
	inner func(c *restfulresolver.Context) (any, error),
	headers ...string,
) *logger.MockLogger {
	t.Helper()
	log := logger.CreateMockLogger(true)
	resources := fs.NewResourcesManager()
	resources.Add(
		fs.Post("outer", func(c fs.Context, _ any) (any, error) {
			run(c.(*restfulresolver.Context))
			return nil, nil
		}),
		fs.NewResource("inner", func(c fs.Context, _ any) (any, error) {
			return inner(c.(*restfulresolver.Context))
		}, &fs.Meta{Put: "/inner/:id"}),
		fs.NewResource("special", func(fs.Context, any) (any, error) {
			t.Error("a forwarded request must not reach another resource")
			return nil, nil
		}, &fs.Meta{Delete: "/inner/special"}),
	)
	require.NoError(t, resources.Init())
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources, Logger: log,
	}).Server()
	req := httptest.NewRequest("POST", "/outer?outer=1", strings.NewReader(`{"outer": true}`))
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := server.Test(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, 200, resp.StatusCode, string(body))

	return log
}

func TestForward(t *testing.T) {
	log := forwardFrom(t, func(c *restfulresolver.Context) {
		forwarder := c.Forwarder()
		for range 2 {
			response := forwarder.Do(t.Context(), restfulresolver.ForwardRequest{
				ResourceID: "inner", Method: "PUT", Path: "/inner/" + url.PathEscape("a/b ?"),
				Query: url.Values{"q": {"private & more"}}, Body: []byte(`{"a": 1}`),
			})
			assert.Equal(t, 200, response.Status)
			assert.JSONEq(t, `{"data": "`+c.TraceID()+` `+c.IP()+`"}`, string(response.Body))
		}
		assert.Equal(t, "1", c.Arg("outer"), "the outer request must not change")
	}, func(c *restfulresolver.Context) (any, error) {
		body, err := c.Body()
		require.NoError(t, err)
		assert.JSONEq(t, `{"a": 1}`, string(body))
		assert.Equal(t, "private & more", c.Arg("q"))
		assert.Empty(t, c.Arg("outer"))
		assert.Equal(t, "Bearer x", c.Header("Authorization"))
		assert.Equal(t, "kept", c.Header("X-Tenant"))
		for _, name := range []string{"Cookie", "Origin", "X-Auth-Token", "Accept-Encoding", "Range", "If-None-Match"} {
			assert.Empty(t, c.Header(name), name)
		}
		return c.TraceID() + " " + c.IP(), nil
	},
		"Authorization", "Bearer x", "X-Tenant", "kept", "Cookie", "token=x", "Origin", "https://a.local",
		"X-Auth-Token", "x", "Accept-Encoding", "gzip", "Range", "bytes=0-1", "If-None-Match", "x",
	)
	for _, message := range log.All() {
		assert.NotContains(t, message.String(), "private")
	}
}

func TestForwardToTheWrongResource(t *testing.T) {
	forwardFrom(t, func(c *restfulresolver.Context) {
		for _, path := range []string{"/inner/special", "/nothing"} {
			response := c.Forwarder().Do(t.Context(), restfulresolver.ForwardRequest{ResourceID: "inner", Method: "DELETE", Path: path})
			assert.GreaterOrEqual(t, response.Status, 400, path)
		}
	}, func(*restfulresolver.Context) (any, error) { return nil, nil })
}

func TestForwardTimeout(t *testing.T) {
	var inner context.Context
	forwardFrom(t, func(c *restfulresolver.Context) {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		response := c.Forwarder().Do(ctx, restfulresolver.ForwardRequest{ResourceID: "inner", Method: "PUT", Path: "/inner/1"})
		assert.GreaterOrEqual(t, response.Status, 400)
		require.NoError(t, c.Err(), "the outer request goes on")
		response = c.Forwarder().Do(t.Context(), restfulresolver.ForwardRequest{ResourceID: "inner", Method: "PUT", Path: "/inner/2"})
		assert.Equal(t, 200, response.Status)
		assert.NoError(t, inner.Err(), "hooks can go on after the answer")
	}, func(c *restfulresolver.Context) (any, error) {
		if c.Arg("id") == "2" {
			inner = c
			return nil, nil
		}
		select {
		case <-c.Done():
			return nil, c.Err()
		case <-time.After(10 * time.Second):
			return nil, nil
		}
	})
}

// TestForwardShutdown checks that a shutdown does not wait for the forwarded request longer
// than for the request that it belongs to.
func TestForwardShutdown(t *testing.T) {
	started, ended := make(chan struct{}), make(chan error, 1)
	resources := fs.NewResourcesManager()
	resources.Add(
		fs.Post("outer", func(c fs.Context, _ any) (any, error) {
			c.(*restfulresolver.Context).Forwarder().Do(context.Background(), restfulresolver.ForwardRequest{
				ResourceID: "inner", Method: "PUT", Path: "/inner",
			})
			return nil, nil
		}),
		fs.Put("inner", func(c fs.Context, _ any) (any, error) {
			close(started)
			select {
			case <-c.Done():
				ended <- c.Err()
			case <-time.After(5 * time.Second):
				ended <- nil
			}
			return nil, nil
		}),
	)
	require.NoError(t, resources.Init())
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources, Logger: logger.CreateMockLogger(true),
	}).Server()
	go func() {
		if resp, err := server.Test(httptest.NewRequest("POST", "/outer", nil)); err == nil {
			_ = resp.Body.Close()
		}
	}()
	receive(t, started)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_ = server.ShutdownWithContext(ctx)
	assert.ErrorIs(t, receive(t, ended), context.Canceled)
}
