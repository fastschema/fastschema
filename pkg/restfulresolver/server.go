package restfulresolver

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"sync"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/compress"
	"github.com/gofiber/fiber/v2/utils"
	"github.com/valyala/fasthttp"
)

type Server struct {
	*fiber.App

	logger logger.Logger
	unused *unusedConns
	ws     *wsGuard

	canceled   chan struct{} // closed when running requests should give up
	cancelOnce sync.Once
}

type Config struct {
	AppName            string
	MaxRequestBodySize int
	JSONEncoder        utils.JSONMarshal
	Logger             logger.Logger
	TrustedProxies     []netip.Prefix

	// WebSocketOrigins are the origins of ParseWebSocketOrigins. The host of the
	// server is always allowed.
	WebSocketOrigins []string
	// MaxWebSocketConnections is DefaultMaxWebSocketConnections if it is zero. A
	// negative value turns the limit off.
	MaxWebSocketConnections int
}

// ErrorStatus reports the HTTP status an error is served with. It is the single
// source of truth shared by the error handler, which writes the status, and the
// request log, which reports it: fiber writes the status only after every
// middleware has unwound, so the log cannot read it back from the response.
func ErrorStatus(err error) int {
	var appErr *errors.Error
	if errors.As(err, &appErr) && appErr.Status != 0 {
		return appErr.Status
	}

	var fiberErr *fiber.Error
	if errors.As(err, &fiberErr) {
		return fiberErr.Code
	}

	return fiber.StatusInternalServerError
}

// errorHandler mirrors fiber.DefaultErrorHandler but also honors the status of
// an errors.Error. Without it an errors.Unauthorized returned to fiber would be
// served as 500, because fiber only recognizes its own error type.
func errorHandler(c *fiber.Ctx, err error) error {
	c.Set(fiber.HeaderContentType, fiber.MIMETextPlainCharsetUTF8)
	return c.Status(ErrorStatus(err)).SendString(publicMessage(err))
}

func New(config Config) *Server {
	app := fiber.New(fiber.Config{
		AppName:               config.AppName,
		StrictRouting:         false,
		CaseSensitive:         true,
		EnablePrintRoutes:     false,
		DisableStartupMessage: true,
		JSONEncoder:           config.JSONEncoder,
		BodyLimit:             config.MaxRequestBodySize,
		ErrorHandler:          errorHandler,
		// Prefork:       true,
		// Immutable:     true,
	})

	app.Hooks().OnListen(func(listenData fiber.ListenData) error {
		address := listenData.Host + ":" + listenData.Port
		if config.Logger != nil {
			config.Logger.Info("Server listening on " + address)
		}

		return nil
	})

	app.Hooks().OnShutdown(func() error {
		config.Logger.Info("Server is shutting down")
		return nil
	})

	// Clients must not send another request on a connection that is about to be
	// closed.
	app.Server().CloseOnShutdown = true
	app.Server().ConnState = func(conn net.Conn, state fasthttp.ConnState) {
		if tracked, ok := conn.(*trackedConn); ok && state == fasthttp.StateHijacked {
			tracked.hijacked.Store(true)
		}
	}

	canceled := make(chan struct{})
	app.Use(func(c *fiber.Ctx) error {
		// A forwarded request has its own limit.
		if c.Locals(localCanceled) == nil {
			c.Locals(localCanceled, (<-chan struct{})(canceled))
		}
		return c.Next()
	})

	app.Use(compress.New(compress.Config{
		Level: compress.LevelBestSpeed, // 1
	}))

	if len(config.TrustedProxies) > 0 {
		app.Use(createMiddlewareClientIP(config.TrustedProxies))
	}

	return &Server{
		App:      app,
		logger:   config.Logger,
		unused:   &unusedConns{},
		ws:       newWSGuard(config.WebSocketOrigins, config.MaxWebSocketConnections),
		canceled: canceled,
	}
}

// ShutdownWithContext stops accepting connections and waits until all requests
// are finished or the context is done. The contexts of the requests that are
// still running are canceled then.
func (s *Server) ShutdownWithContext(ctx context.Context) error {
	done := make(chan struct{})
	defer close(done)
	go s.unused.closeUntil(done)

	defer s.cancelOnce.Do(func() { close(s.canceled) })

	s.unused.shuttingDown.Store(true)
	if err := s.App.ShutdownWithContext(ctx); err != nil {
		return err
	}
	s.unused.closeKept()

	return nil
}

// Shutdown is ShutdownWithContext without a limit.
func (s *Server) Shutdown() error {
	return s.ShutdownWithContext(context.Background())
}

// Test sends a request to the server without a network. It waits up to 30 seconds
// for the response, unless there is another timeout.
func (s *Server) Test(req *http.Request, msTimeout ...int) (resp *http.Response, err error) {
	if len(msTimeout) == 0 {
		msTimeout = []int{30_000}
	}

	return s.App.Test(req, msTimeout...)
}

func (s *Server) Listen(address string) error {
	listener, err := net.Listen(s.Config().Network, address)
	if err != nil {
		return fmt.Errorf("failed to listen: %w", err)
	}

	return s.Listener(&trackedListener{Listener: listener, unused: s.unused})
}

func (s *Server) Use(handlers ...Handler) {
	middlewares := []any{}
	transformedHandlers := TransformHandlers(nil, handlers, s.logger)
	for _, handler := range transformedHandlers {
		middlewares = append(middlewares, handler)
	}

	s.App.Use(middlewares...)
}

func (s *Server) Group(prefix string, r *fs.Resource, handlers ...Handler) *Router {
	var fiberHandlers []fiber.Handler

	for _, handler := range handlers {
		fiberHandlers = append(fiberHandlers, func(c *fiber.Ctx) error {
			return handler(CreateContext(r, c, s.logger))
		})
	}

	g := s.App.Group(prefix, fiberHandlers...).(*fiber.Group)

	return &Router{
		fiberGroup: g,
		App:        s.App,
		logger:     s.logger,
		ws:         s.ws,
	}
}

func (s *Server) Static(prefix, root string, configs ...fs.StaticConfig) {
	config := fiber.Static{}

	if len(configs) > 0 {
		config = fiber.Static{
			Index:         configs[0].Index,
			Browse:        configs[0].Browse,
			MaxAge:        configs[0].MaxAge,
			Compress:      configs[0].Compress,
			ByteRange:     configs[0].ByteRange,
			Download:      configs[0].Download,
			CacheDuration: configs[0].CacheDuration,
		}
	}
	s.App.Static(prefix, root, config)
}

func (s *Server) Get(path string, handler Handler, resources ...*fs.Resource) {
	name, handlers := GetHandlerInfo(handler, s.logger, resources...)
	s.App.Get(path, handlers...).Name(name)
}

func (s *Server) Head(path string, handler Handler, resources ...*fs.Resource) {
	name, handlers := GetHandlerInfo(handler, s.logger, resources...)
	s.App.Head(path, handlers...).Name(name)
}

func (s *Server) Post(path string, handler Handler, resources ...*fs.Resource) {
	name, handlers := GetHandlerInfo(handler, s.logger, resources...)
	s.App.Post(path, handlers...).Name(name)
}

func (s *Server) Put(path string, handler Handler, resources ...*fs.Resource) {
	name, handlers := GetHandlerInfo(handler, s.logger, resources...)
	s.App.Put(path, handlers...).Name(name)
}

func (s *Server) Delete(path string, handler Handler, resources ...*fs.Resource) {
	name, handlers := GetHandlerInfo(handler, s.logger, resources...)
	s.App.Delete(path, handlers...).Name(name)
}

func (s *Server) Connect(path string, handler Handler, resources ...*fs.Resource) {
	name, handlers := GetHandlerInfo(handler, s.logger, resources...)
	s.App.Connect(path, handlers...).Name(name)
}

func (s *Server) Options(path string, handler Handler, resources ...*fs.Resource) {
	name, handlers := GetHandlerInfo(handler, s.logger, resources...)
	s.App.Options(path, handlers...).Name(name)
}

func (s *Server) Trace(path string, handler Handler, resources ...*fs.Resource) {
	name, handlers := GetHandlerInfo(handler, s.logger, resources...)
	s.App.Trace(path, handlers...).Name(name)
}

func (s *Server) Patch(path string, handler Handler, resources ...*fs.Resource) {
	name, handlers := GetHandlerInfo(handler, s.logger, resources...)
	s.App.Patch(path, handlers...).Name(name)
}
