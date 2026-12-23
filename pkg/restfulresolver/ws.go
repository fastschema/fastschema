package restfulresolver

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	fhws "github.com/fasthttp/websocket"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/gofiber/contrib/websocket"
	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"
)

var closeNormals = []fs.WSCloseType{
	fs.WSCloseNormalClosure,
	fs.WSCloseGoingAway,
}

const (
	// wsWriteTimeout is how long a client has to receive a message.
	wsWriteTimeout    = 10 * time.Second
	maxWSCloseMessage = 123
)

var errWSClientReleased = errors.New("wsclient: connection is closed")

type WSClient struct {
	mu       sync.Mutex // serializes writes, the connection supports only one writer
	released bool       // set when the handler ended and conn belongs to the pool again
	conn     *websocket.Conn
	id       string
}

func NewWSClient(conn *websocket.Conn) *WSClient {
	return &WSClient{
		conn: conn,
		id:   utils.RandomString(16),
	}
}

// ID returns the ID of the connection.
func (c *WSClient) ID() string {
	return c.id
}

// Close closes the connection without any error.
func (c *WSClient) Close(msgs ...string) error {
	return c.CloseWithCode(fs.WSCloseNormalClosure, append(msgs, "")[0])
}

// CloseWithCode closes the connection with the given code and message. The
// connection is also closed if the message cannot be sent.
func (c *WSClient) CloseWithCode(code fs.WSCloseType, msg string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.released {
		return errWSClientReleased
	}

	// The control frames of the protocol are limited to 125 bytes, including
	// two bytes for the code.
	if len(msg) > maxWSCloseMessage {
		msg = strings.ToValidUTF8(msg[:maxWSCloseMessage], "")
	}

	writeErr := c.write(websocket.CloseMessage, websocket.FormatCloseMessage(code.Int(), msg))
	closeErr := c.conn.Close()
	if writeErr != nil {
		return fmt.Errorf("wsclient: failed to write close message: %w", writeErr)
	}

	if closeErr != nil {
		return fmt.Errorf("wsclient: failed to close conn: %w", closeErr)
	}

	return nil
}

// write writes a message. A peer that does not read must not block it forever.
func (c *WSClient) write(messageType int, data []byte) error {
	if err := c.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout)); err != nil {
		return err
	}

	return c.conn.WriteMessage(messageType, data)
}

// Read reads the next message from the WebSocket connection.
func (c *WSClient) Read() (messageType fs.WSMessageType, p []byte, err error) {
	mt, p, err := c.conn.ReadMessage()
	return fs.WSMessageType(mt), p, err
}

// Write writes the given data to the WebSocket connection.
// If no message types are provided, it defaults to TextMessage.
func (c *WSClient) Write(data []byte, messageTypes ...fs.WSMessageType) error {
	messageTypes = append(messageTypes, fs.WSMessageText)

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.released {
		return errWSClientReleased
	}

	return c.write(messageTypes[0].Int(), data)
}

// release detaches the client from the connection. It must be called before the
// websocket handler returns, because the connection objects are reused for other
// clients after that.
func (c *WSClient) release() {
	if !c.mu.TryLock() {
		// A write is in progress and may be blocked by a peer that does not read.
		_ = c.conn.Close()
		c.mu.Lock()
	}
	defer c.mu.Unlock()

	c.released = true
}

// IsCloseNormal checks if the close error is a normal closure.
func (c *WSClient) IsCloseNormal(err error) bool {
	var wce *fhws.CloseError
	if errors.As(err, &wce) && utils.Contains(closeNormals, fs.WSCloseTypeFromInt(wce.Code)) {
		return true
	}

	return false
}

type BaseContext = Context

type WSContext struct {
	*BaseContext

	wsClient *WSClient
}

// CreateWSContext creates the context of a websocket handler. The handler runs
// when the request is finished and fiber uses its context for other requests, so
// c must be a copy that is made with copyRequestContext.
func CreateWSContext(r *fs.Resource, c *fiber.Ctx, logger logger.Logger, wsClient *WSClient) *WSContext {
	canceled, _ := wsClient.conn.Locals(localCanceled).(<-chan struct{})

	return &WSContext{
		BaseContext: &Context{
			ctx:         c,
			fasthttpCtx: c.Context(),
			canceled:    canceled,
			args:        make(map[string]string),
			resource:    r,
			logger:      logger,
		},
		wsClient: wsClient,
	}
}

// copyRequestContext returns a context with a copy of the request, which stays
// valid after the request is finished. Its response is not sent.
func copyRequestContext(c *fiber.Ctx) *fiber.Ctx {
	requestCtx := &fasthttp.RequestCtx{}
	c.Request().CopyTo(&requestCtx.Request)

	return c.App().AcquireCtx(requestCtx)
}

// Value returns the locals of the request like the context of other requests.
func (c *WSContext) Value(key any) any {
	if key, ok := key.(string); ok {
		return c.Locals(key)
	}

	return nil
}

// IP returns the address of the client.
func (c *WSContext) IP() string {
	if ip, ok := c.Locals(localClientIP).(string); ok {
		return ip
	}

	return c.wsClient.conn.IP()
}

// Next does nothing, there are no other handlers for a websocket.
func (c *WSContext) Next() error {
	return nil
}

func (c *WSContext) Arg(name string, defaults ...string) string {
	if v := c.args[name]; v != "" {
		return v
	}

	if len(defaults) > 0 {
		return defaults[0]
	}

	return ""
}

func (c *WSContext) ArgInt(name string, defaults ...int) int {
	v, err := strconv.Atoi(c.Arg(name))
	if err != nil && len(defaults) > 0 {
		return defaults[0]
	}

	return v
}

func (c *WSContext) Locals(key string, defaults ...any) any {
	return c.wsClient.conn.Locals(key, defaults...)
}

func (c *WSContext) Local(key string, value ...any) (val any) {
	return c.Locals(key, value...)
}

func (c *WSContext) TraceID() string {
	return fmt.Sprintf("%v", c.Locals(fs.TraceID))
}

func (c *WSContext) Logger() logger.Logger {
	return c.logger.WithContext(logger.LogContext{fs.TraceID: c.TraceID()}, 1)
}

func (c *WSContext) User() *fs.User {
	if user, ok := c.Locals("user").(*fs.User); ok {
		return user
	}

	return nil
}

func (c *WSContext) WSClient() fs.WSClient {
	return c.wsClient
}

func WSResourceHandler(r *fs.Resource, hooks *fs.Hooks, router *Router) {
	path := r.Meta().WS
	router.fiberGroup.Use(path, func(c *fiber.Ctx) error {
		if websocket.IsWebSocketUpgrade(c) {
			return c.Next()
		}
		return fiber.ErrUpgradeRequired
	})

	router.fiberGroup.Get(path, func(ctx *fiber.Ctx) error {
		if err := router.ws.check(CreateContext(r, ctx, router.logger)); err != nil {
			return err
		}

		request := copyRequestContext(ctx)
		args := make(map[string]string)
		for name, value := range CreateContext(r, ctx, router.logger).Args() {
			args[strings.Clone(name)] = strings.Clone(value)
		}

		bodyLimit := ctx.App().Config().BodyLimit
		handler := websocket.New(func(conn *websocket.Conn) {
			// A message is limited like the body of other requests.
			conn.SetReadLimit(int64(bodyLimit))

			client := NewWSClient(conn)
			defer client.release()
			defer router.ws.release()
			if !router.ws.acquire() {
				_ = client.CloseWithCode(fs.WSCloseTryAgainLater, "too many connections")
				return
			}

			c := CreateWSContext(r, request, router.logger, client)
			c.args = args

			defer func() {
				if r := recover(); r != nil {
					logPanic(c.Logger(), r)
					_ = client.CloseWithCode(fs.WSCloseInternalServerErr, "internal server error")
				}
			}()

			if hooks != nil {
				for _, hook := range hooks.PreResolve {
					if err := hook(c); err != nil {
						if message := publicMessage(err); message != err.Error() {
							c.Logger().Error(err)
						}
						if closeErr := client.Close(publicMessage(err)); closeErr != nil {
							router.logger.Error(closeErr)
						}
						return
					}
				}
			}

			if _, err := r.Handler()(c); err != nil {
				router.logger.Error(err)
			}
		}, websocket.Config{
			Subprotocols: []string{"Authorization"},
		})

		return handler(ctx)
	})
}
