package restfulresolver

import (
	"net/http"
	"strings"

	"github.com/gofiber/fiber/v2"
)

const (
	healthLivePath  = "/health/live"
	healthReadyPath = "/health/ready"
)

// Both locals are only set for requests to the health addresses.
const (
	localProbe         = "fastschema.probe"          // nothing of the app has the address
	localProbeAnswered = "fastschema.probe_answered" // the answer is the one of answerProbe
)

// registerHealth adds the addresses for load balancers and orchestrators. They come
// after everything else, so the resources and files of an app win if they have the
// same address. They are not resources, because there is nothing to permit.
func (r *RestfulResolver) registerHealth() {
	if r.config.Ready == nil {
		return
	}

	app := r.server.App
	r.probes = map[string]bool{}
	for _, path := range []string{healthLivePath, healthReadyPath} {
		for _, method := range []string{fiber.MethodGet, fiber.MethodHead} {
			r.probes[method+path] = true
		}
	}
	for _, route := range app.GetRoutes(true) {
		for _, path := range []string{healthLivePath, healthReadyPath} {
			if fiber.RoutePatternMatch(path, route.Path, app.Config()) {
				delete(r.probes, route.Method+path)
			}
		}
	}

	// Statics are not in the list of routes. Whether a file exists is only known during
	// the request, so all addresses below their path are left out.
	for _, static := range r.config.StaticFSs {
		pattern := strings.TrimSuffix(static.BasePath, "/") + "*"
		for _, path := range []string{healthLivePath, healthReadyPath} {
			if fiber.RoutePatternMatch(path, pattern, app.Config()) {
				delete(r.probes, fiber.MethodGet+path)
				delete(r.probes, fiber.MethodHead+path)
			}
		}
	}

	// Routes for GET would change the answer to other methods, too.
	app.Use("/health", func(c *fiber.Ctx) error {
		if method := c.Method(); method != fiber.MethodGet && method != fiber.MethodHead {
			return c.Next()
		}

		switch strings.TrimRight(c.Path(), "/") {
		case healthLivePath:
			return answerProbe(c, true)
		case healthReadyPath:
			return answerProbe(c, r.config.Ready())
		default:
			return c.Next()
		}
	})
}

// markProbe marks the requests that no resource or static of the app can answer. Their
// token is ignored, because checking it can need the database.
func (r *RestfulResolver) markProbe(c *Context) error {
	path := c.ctx.Path()
	if strings.HasPrefix(path, "/health/") && r.probes[c.ctx.Method()+strings.TrimRight(path, "/")] {
		c.ctx.Locals(localProbe, true)
	}

	return c.Next()
}

// answerProbe never tells why the app is not available, because anyone can ask.
func answerProbe(c *fiber.Ctx, available bool) error {
	c.Locals(localProbeAnswered, true)
	c.Set(fiber.HeaderCacheControl, "no-store")

	// The status is always set, because statics leave a 404 behind.
	if !available {
		return c.Status(http.StatusServiceUnavailable).JSON(fiber.Map{"status": "unavailable"})
	}

	return c.Status(http.StatusOK).JSON(fiber.Map{"status": "ok"})
}
