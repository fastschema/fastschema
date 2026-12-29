// Package mcpservice lets AI clients use the content over the Model Context Protocol. A
// client sends an API key, and every tool sends the request of the REST API to the content
// resources, so it can do what the key can do there and nothing else.
package mcpservice

import (
	"net/http"
	"strings"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/apikey"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/schema"
)

const (
	maxRequestSize = 1 << 20   // bytes
	maxAnswerSize  = 256 << 10 // bytes of the data of a tool
	maxConcurrency = 8         // requests of a key at the same time
	callTimeout    = 30 * time.Second

	// maxDepth is a bit more than what the content API accepts for a record.
	maxDepth = 220

	// maxQuerySize is for a filter and for an order. The REST API gets them in the URL, whose
	// size the server limits.
	maxQuerySize = 8 << 10 // bytes
)

type AppLike interface {
	SchemaBuilder() *schema.Builder
}

// Permissions describes what a user can do. The content resources check every request.
type Permissions interface {
	UserMayUse(user *fs.User, resourceID string) (allowed, conditional bool)
}

type Options struct {
	Name    string // of the app
	APIPath string // such as /api

	// OriginAllowed reports whether a page with this origin may use the server.
	OriginAllowed func(origin string) bool
	// Timeout is for a call of a tool, 30 seconds if it is zero.
	Timeout time.Duration
}

type MCPService struct {
	app         AppLike
	permissions Permissions
	options     Options
	handler     http.Handler
	running     *running
}

func New(app AppLike, permissions Permissions) *MCPService {
	return &MCPService{app: app, permissions: permissions, running: &running{keys: map[string]int{}}}
}

// Configure prepares the server. Without it, there is no resource.
func (s *MCPService) Configure(options Options) {
	if options.Timeout == 0 {
		options.Timeout = callTimeout
	}
	s.options = options
	s.handler = newHandler(s)
}

func (s *MCPService) CreateResource(api *fs.Resource) {
	// Guard and Serve check the key. It needs no permission of its own.
	api.Add(fs.Post(resourceName, s.Serve, &fs.Meta{Public: true}))
}

const (
	resourceName = "mcp"
	localGuarded = "fastschema.mcp_guarded"
	challenge    = `Bearer realm="FastSchema"`
)

// Guard is a middleware that comes before the one that reads the user. It refuses pages of
// other origins and requests without a key, and adds the header of a 401 answer.
func (s *MCPService) Guard(ctx fs.Context) error {
	c, ok := ctx.(*restfulresolver.Context)
	if !ok || !strings.EqualFold(strings.TrimRight(c.Path(), "/"), s.options.APIPath+"/"+resourceName) {
		return ctx.Next()
	}

	if origin := c.Header("Origin"); origin != "" && !s.options.OriginAllowed(origin) {
		return errors.Forbidden("The origin is not allowed")
	}

	// The rest of the app also accepts a key in X-Auth-Token, which would win.
	scheme, token, _ := strings.Cut(strings.TrimSpace(c.Header("Authorization")), " ")
	if !strings.EqualFold(scheme, "Bearer") || !apikey.Is(strings.TrimSpace(token)) || c.Header("X-Auth-Token") != "" {
		c.Header("WWW-Authenticate", challenge)
		return errors.Unauthorized("An API key is required in the header Authorization: Bearer")
	}

	// Without it, the server would answer 500 to a method that has no resource.
	if c.Method() != http.MethodPost {
		c.Header("Allow", http.MethodPost)
		return c.Status(http.StatusMethodNotAllowed).JSON(fs.NewResult(nil, &errors.Error{
			Message: "The server has no streams and no sessions. Send every message with POST",
		}))
	}

	c.Local(localGuarded, true)
	err := c.Next()
	if err == nil && c.Response().StatusCode() == http.StatusUnauthorized {
		c.Header("WWW-Authenticate", challenge+`, error="invalid_token"`)
	}

	return err
}
