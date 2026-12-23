package restfulresolver

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/gofiber/fiber/v2"
)

// DefaultMaxWebSocketConnections is the limit if none is configured.
const DefaultMaxWebSocketConnections = 10_000

const anyOrigin = "*"

var errTooManyWebSockets = errors.CreateErrorFn(http.StatusServiceUnavailable)

// ParseWebSocketOrigins checks and normalizes the origins, such as
// https://app.example.com, whose pages may open websockets with the cookie of a
// user. "*" allows all of them.
func ParseWebSocketOrigins(values []string) ([]string, error) {
	origins := make([]string, 0, len(values))
	for _, value := range values {
		if value == anyOrigin {
			origins = append(origins, value)
			continue
		}

		origin, _ := parseOrigin(value)
		if origin == "" {
			return nil, fmt.Errorf("invalid websocket origin %q, it must look like https://app.example.com", value)
		}
		origins = append(origins, origin)
	}

	return origins, nil
}

// parseOrigin returns the origin and the host name of a URL, or empty strings.
func parseOrigin(value string) (origin, hostname string) {
	u, err := url.Parse(value)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return "", ""
	}

	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	switch scheme {
	case "http":
		host = strings.TrimSuffix(host, ":80")
	case "https":
		host = strings.TrimSuffix(host, ":443")
	}

	return scheme + "://" + host, strings.ToLower(u.Hostname())
}

// wsGuard decides which websockets of a server are opened.
type wsGuard struct {
	origins []string
	max     int64 // no limit if it is negative
	open    atomic.Int64
}

func newWSGuard(origins []string, maxConnections int) *wsGuard {
	if maxConnections == 0 {
		maxConnections = DefaultMaxWebSocketConnections
	}

	return &wsGuard{origins: origins, max: int64(maxConnections)}
}

// check returns an error if the request must not be upgraded.
func (g *wsGuard) check(c *Context) error {
	if g.max >= 0 && g.open.Load() >= g.max {
		return errTooManyWebSockets("Too many websocket connections")
	}

	// Browsers send the cookies of a user with the websockets of any page. All
	// other tokens are only known to the page of the client itself.
	if c.explicitToken() != "" || c.Cookie("token") == "" {
		return nil
	}

	if !g.originAllowed(c.ctx) {
		return errors.Forbidden("The origin of the websocket is not allowed")
	}

	return nil
}

func (g *wsGuard) originAllowed(c *fiber.Ctx) bool {
	header := c.Get(fiber.HeaderOrigin)
	if header == "" {
		return true // Not a browser.
	}

	if utils.Contains(g.origins, anyOrigin) {
		return true
	}

	origin, hostname := parseOrigin(header)
	if origin == "" {
		return false
	}

	// Cookies do not depend on the port either.
	for _, host := range []string{string(c.Context().Host()), c.Hostname()} {
		if _, name := parseOrigin("http://" + host); name == hostname {
			return true
		}
	}

	return utils.Contains(g.origins, origin)
}

// acquire counts a connection, and returns false if there are too many. release
// must be called in both cases.
func (g *wsGuard) acquire() bool {
	open := g.open.Add(1)
	return g.max < 0 || open <= g.max
}

func (g *wsGuard) release() {
	g.open.Add(-1)
}
