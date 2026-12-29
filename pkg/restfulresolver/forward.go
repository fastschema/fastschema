package restfulresolver

import (
	"bytes"
	"context"
	"net"
	"net/url"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"
)

// localForwarded has the ID of the resource that must answer a forwarded request.
const localForwarded = "fastschema.forwarded"

// Forwarder sends requests of a client to other resources of the same server, without a
// network. They are handled like any request of this client: with all middlewares, hooks
// and permission checks. It has a copy of what it needs, so another goroutine can use it.
type Forwarder struct {
	handler    fasthttp.RequestHandler
	header     fasthttp.RequestHeader
	remoteAddr net.Addr
	canceled   <-chan struct{}
}

// ForwardRequest is a request for a resource.
type ForwardRequest struct {
	// ResourceID is the resource that must answer. A part of the path can come from the
	// client, and another resource could have the same path.
	ResourceID string
	Method     string
	Path       string // with escaped parts
	Query      url.Values
	Body       []byte // JSON
}

// ForwardResponse is what the resource answers.
type ForwardResponse struct {
	Status int
	Body   []byte
}

// notForwarded are the headers that belong to the first request only. Everything else can
// matter for the middlewares of an app.
var notForwarded = []string{
	fiber.HeaderAccept, fiber.HeaderAcceptEncoding, fiber.HeaderConnection, fiber.HeaderContentEncoding,
	fiber.HeaderContentLength, fiber.HeaderContentType, fiber.HeaderCookie, fiber.HeaderExpect,
	fiber.HeaderIfMatch, fiber.HeaderIfModifiedSince, fiber.HeaderIfNoneMatch, fiber.HeaderIfRange,
	fiber.HeaderIfUnmodifiedSince, fiber.HeaderOrigin, fiber.HeaderRange, fiber.HeaderReferer,
	fiber.HeaderTransferEncoding, fiber.HeaderUpgrade, "X-Auth-Token", "Sec-WebSocket-Protocol",
}

// Forwarder returns a forwarder for the client of the request.
func (c *Context) Forwarder() *Forwarder {
	f := &Forwarder{
		handler:    c.ctx.App().Handler(),
		remoteAddr: c.fasthttpCtx.RemoteAddr(),
		canceled:   c.Done(),
	}
	c.ctx.Request().Header.CopyTo(&f.header)
	for _, name := range notForwarded {
		f.header.Del(name)
	}
	f.header.Set(HeaderRequestID, c.TraceID())

	return f
}

// Do sends a request and waits for the answer. The context limits the time of its queries.
func (f *Forwarder) Do(ctx context.Context, r ForwardRequest) *ForwardResponse {
	var request fasthttp.Request
	f.header.CopyTo(&request.Header)
	request.Header.SetMethod(r.Method)
	uri := r.Path
	if len(r.Query) > 0 {
		uri += "?" + r.Query.Encode()
	}
	request.SetRequestURI(uri)
	if r.Body != nil {
		request.Header.SetContentType(fiber.MIMEApplicationJSON)
		request.SetBody(r.Body)
	}

	// The request must not end when it is answered, because its hooks can still use the
	// context.
	canceled, answered := make(chan struct{}), make(chan struct{})
	defer close(answered)
	go func() {
		select {
		case <-ctx.Done():
			close(canceled)
		case <-f.canceled:
			close(canceled)
		case <-answered:
		}
	}()

	var c fasthttp.RequestCtx
	c.Init(&request, f.remoteAddr, nil)
	c.SetUserValue(localCanceled, (<-chan struct{})(canceled))
	c.SetUserValue(localForwarded, r.ResourceID)
	f.handler(&c)

	return &ForwardResponse{Status: c.Response.StatusCode(), Body: bytes.Clone(c.Response.Body())}
}

func isForwarded(c *Context) bool {
	return c.ctx.Locals(localForwarded) != nil
}

// checkForwarded refuses a forwarded request that has reached the wrong resource.
func checkForwarded(c *Context, r *fs.Resource) error {
	if id := c.ctx.Locals(localForwarded); id != nil && id != r.ID() {
		return errors.NotFound("The resource does not exist")
	}

	return nil
}
