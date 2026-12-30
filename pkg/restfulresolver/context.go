package restfulresolver

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"
)

const localCanceled = "fastschema.canceled"

type Context struct {
	ctx         *fiber.Ctx           `json:"-"`
	fasthttpCtx *fasthttp.RequestCtx `json:"-"`
	canceled    <-chan struct{}      `json:"-"`

	args     map[string]string
	argsOnce sync.Once
	resource *fs.Resource
	result   *fs.Result
	entity   *entity.Entity
	bodyErr  error // of decodeBody
	logger   logger.Logger
}

func (c *Context) Result(results ...*fs.Result) *fs.Result {
	if len(results) > 0 {
		c.result = results[0]
	}

	return c.result
}

func (c *Context) SetArg(name, value string) string {
	c.Args()[name] = value
	return value
}

// Args returns the parameters of the path and of the query. They are only read if
// they are needed, because every middleware has its own context.
func (c *Context) Args() map[string]string {
	c.argsOnce.Do(func() {
		if c.args != nil {
			return
		}

		params, queries := c.ctx.AllParams(), c.ctx.Queries()
		c.args = make(map[string]string, len(params)+len(queries))
		maps.Copy(c.args, queries)
		maps.Copy(c.args, params)
	})

	return c.args
}

func (c *Context) Arg(name string, defaults ...string) string {
	v, ok := c.Args()[name]
	if !ok && len(defaults) > 0 {
		return defaults[0]
	}

	return v
}

func (c *Context) ArgInt(name string, defaults ...int) int {
	v, err := strconv.Atoi(c.Arg(name))
	if err != nil && len(defaults) > 0 {
		return defaults[0]
	}

	return v
}

func (c *Context) Context() *fasthttp.RequestCtx {
	return c.ctx.Context()
}

func (c *Context) Deadline() (deadline time.Time, ok bool) {
	return c.fasthttpCtx.Deadline()
}

// Done is closed when the server shuts down and does not wait for the request
// any longer. The context of fasthttp is already canceled when the shutdown
// begins, which would make the queries of all running requests fail.
func (c *Context) Done() <-chan struct{} {
	if c.canceled != nil {
		return c.canceled
	}

	return c.fasthttpCtx.Done()
}

func (c *Context) Err() error {
	if c.canceled == nil {
		return c.fasthttpCtx.Err()
	}

	select {
	case <-c.canceled:
		return context.Canceled
	default:
		return nil
	}
}

func (c *Context) Value(key any) any {
	return c.fasthttpCtx.Value(key)
}

// IP returns the address of the client. The X-Forwarded-For header is only used
// if the request comes from a trusted proxy.
func (c *Context) IP() string {
	if ip, ok := c.ctx.Locals(localClientIP).(string); ok {
		return ip
	}

	return c.ctx.IP()
}

// Body returns the body of the request. A compressed body is decompressed.
func (c *Context) Body() ([]byte, error) {
	if err := c.decodeBody(); err != nil {
		return nil, err
	}

	return c.ctx.Body(), nil
}

func (c *Context) Payload() (*entity.Entity, error) {
	if c.entity != nil {
		return c.entity, nil
	}

	body, err := c.Body()
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, nil
	}

	if JSONDepthExceeds(body, maxPayloadDepth) {
		return nil, errPayloadTooDeep
	}

	payload := entity.New()
	if err := payload.UnmarshalJSON(body); err != nil {
		return nil, err
	}

	if containsExpr(payload) {
		return nil, errExprInBody
	}

	c.entity = payload

	return c.entity, nil
}

func (c *Context) BodyParser(out any) error {
	body, err := c.Body()
	if err != nil {
		return err
	}

	if err := rejectExprInBody(body); err != nil {
		return err
	}

	return c.ctx.BodyParser(out)
}

func (c *Context) FormValue(key string, defaultValue ...string) string {
	if err := c.decodeBody(); err != nil {
		return c.ctx.Query(key, defaultValue...)
	}

	return c.ctx.FormValue(key, defaultValue...)
}

func (c *Context) Resource() *fs.Resource {
	return c.resource
}

// AuthToken returns the token of the request. A token that the client sets itself
// is preferred to the cookie, which browsers send with any request.
func (c *Context) AuthToken() string {
	if c.ctx.Locals(localProbe) != nil {
		return "" // See markProbe.
	}

	if token := c.explicitToken(); token != "" {
		return token
	}

	return c.Cookie("token")
}

// explicitToken returns the token from a header or from the subprotocol of a
// websocket, because browsers can not set headers for websockets.
func (c *Context) explicitToken() string {
	// get token from header Authorization
	authorizationHeader := c.Header("Authorization")
	bearer := ""
	if len(authorizationHeader) >= 7 && authorizationHeader[:7] == "Bearer " {
		bearer = authorizationHeader[7:]
	}

	xAuthToken := c.Header("X-Auth-Token")
	if xAuthToken != "" {
		bearer = xAuthToken
	}

	// get token from websocket subprotocol
	if bearer == "" {
		subProtocol := c.Header("Sec-WebSocket-Protocol")
		if len(subProtocol) >= 14 && subProtocol[:14] == "Authorization," {
			bearer = strings.TrimSpace(subProtocol[14:])
		}
	}

	return bearer
}

func (c *Context) TraceID() string {
	traceID := c.ctx.Locals(fs.TraceID)
	if traceID == nil {
		return ""
	}

	return fmt.Sprintf("%v", c.ctx.Locals(fs.TraceID))
}

func (c *Context) Hostname() string {
	return c.ctx.Hostname()
}

func (c *Context) Base() string {
	return c.ctx.Protocol() + "://" + c.ctx.Hostname()
}

// Method returns the method of the request. It stays valid after the request.
func (c *Context) Method() string {
	return strings.Clone(c.ctx.Method())
}

func (c *Context) RouteName() string {
	return c.ctx.Route().Name
}

func (c *Context) OriginalURL() string {
	return c.ctx.OriginalURL()
}

// Path returns the path of the request. It stays valid after the request.
func (c *Context) Path() string {
	return strings.Clone(c.ctx.Path())
}

func (c *Context) Response() *Response {
	return &Response{c.ctx.Response()}
}

func (c *Context) Status(v int) *Context {
	c.ctx.Status(v)
	return c
}

func (c *Context) Local(key string, value ...any) (val any) {
	return c.ctx.Locals(key, value...)
}

func (c *Context) Logger() logger.Logger {
	return c.logger.WithContext(logger.LogContext{fs.TraceID: c.TraceID()}, 0)
}

func (c *Context) WSClient() fs.WSClient {
	return nil
}

func (c *Context) User() *fs.User {
	if user, ok := c.ctx.Locals("user").(*fs.User); ok {
		return user
	}

	return nil
}

func (c *Context) JSON(v any) error {
	return c.ctx.JSON(v)
}

func (c *Context) Header(key string, vals ...string) string {
	if len(vals) > 0 {
		c.ctx.Set(key, vals[0])
		return vals[0]
	}

	return c.ctx.Get(key)
}

// AppendHeader adds values to a response header that is a list.
func (c *Context) AppendHeader(key string, values ...string) {
	c.ctx.Append(key, values...)
}

// Cookie reads the named request cookie, or sets a response cookie when a value
// is supplied. The transport-agnostic fs.Cookie keeps the cookie API on the
// Context interface without leaking the HTTP layer.
func (c *Context) Cookie(name string, values ...*fs.Cookie) string {
	cookieValue := c.ctx.Cookies(name)
	if len(values) > 0 {
		v := values[0]
		cookie := fiber.Cookie{
			Name:     name,
			Value:    v.Value,
			Path:     v.Path,
			Domain:   v.Domain,
			Expires:  v.Expires,
			Secure:   v.Secure,
			HTTPOnly: v.HTTPOnly,
			SameSite: v.SameSite,
		}
		c.ctx.Cookie(&cookie)
		cookieValue = v.Value
	}

	return cookieValue
}

func (c *Context) Next() error {
	return c.ctx.Next()
}

func (c *Context) Send(data []byte) error {
	return c.ctx.Send(data)
}

func (c *Context) Redirect(path string) error {
	return c.ctx.Redirect(path)
}

func (c *Context) Bind(v any) error {
	// if there is no content type header, we assume it's JSON
	if c.ctx.Get("Content-Type") == "" {
		c.ctx.Set("Content-Type", "application/json")
		c.ctx.Request().Header.Set("Content-Type", "application/json")
	}

	return c.BodyParser(v)
}

// Files opens the uploaded files. Their readers are closed with fs.File.Close.
func (c *Context) Files() (_ []*fs.File, err error) {
	if err := c.decodeBody(); err != nil {
		return nil, err
	}

	form, err := c.ctx.MultipartForm()
	if err != nil {
		return nil, err
	}

	files := make([]*fs.File, 0)
	defer func() {
		if err != nil {
			for _, file := range files {
				_ = file.Close()
			}
		}
	}()

	// The map has no order.
	for _, field := range slices.Sorted(maps.Keys(form.File)) {
		for _, fileHeader := range form.File[field] {
			f, err := fileHeader.Open()
			if err != nil {
				return nil, err
			}

			file := &fs.File{
				Name:   fileHeader.Filename,
				Size:   uint64(fileHeader.Size),
				Reader: f,
			}
			files = append(files, file)

			if file.Type, err = fs.DetectReaderContentType(f); err != nil {
				return nil, err
			}
		}
	}

	return files, nil
}

type Response struct {
	*fasthttp.Response
}

func (r *Response) Header(key string, vals ...string) string {
	if len(vals) > 0 {
		r.Response.Header.Add(key, vals[0])
		return vals[0]
	}

	return string(r.Response.Header.Peek(key))
}
