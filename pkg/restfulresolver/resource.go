package restfulresolver

import (
	"context"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/netip"
	"runtime"
	"strings"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/gzipfs"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/filesystem"
)

type RestfulResolver struct {
	config *ResolverConfig
	server *Server
	probes map[string]bool // see markProbe
}

type ResolverConfig struct {
	ResourceManager    *fs.ResourcesManager
	Logger             logger.Logger
	StaticFSs          []*fs.StaticFs
	AppName            string
	MaxRequestBodySize int
	TrustedProxies     []netip.Prefix // Proxies whose X-Forwarded-For header is used
	CORS               *CORS          // The result of ParseCORS, nil allows all origins

	WebSocketOrigins        []string // See Config
	MaxWebSocketConnections int      // See Config

	// Ready reports whether the app can serve requests. The health addresses are only
	// served if it is set.
	Ready func() bool
}

func NewRestfulResolver(config *ResolverConfig) *RestfulResolver {
	if config.AppName == "" {
		config.AppName = "fastschema"
	}
	rs := &RestfulResolver{
		config: config,
	}

	return rs.init(config.Logger)
}

func (r *RestfulResolver) init(logger logger.Logger) *RestfulResolver {
	r.server = New(Config{
		Logger:             logger,
		AppName:            r.config.AppName,
		MaxRequestBodySize: r.config.MaxRequestBodySize,
		TrustedProxies:     r.config.TrustedProxies,

		WebSocketOrigins:        r.config.WebSocketOrigins,
		MaxWebSocketConnections: r.config.MaxWebSocketConnections,
	})
	r.server.Use(append([]Handler{
		CreateMiddlewareCORS(r.config.CORS),
		MiddlewareRecover,
		MiddlewareRequestID,
		MiddlewareCookie,
		CreateMiddlewareRequestLog(r.config.StaticFSs),
		MiddlewareRecover, // The log needs the response of a panic, too.
		r.markProbe,
	}, TransformMiddlewares(r.config.ResourceManager.Middlewares)...)...)

	var getHooks = func() *fs.Hooks {
		return &fs.Hooks{}
	}

	if r.config.ResourceManager.Hooks != nil {
		getHooks = r.config.ResourceManager.Hooks
	}

	manager := r.server.Group(r.config.ResourceManager.Name(), nil)
	RegisterResourceRoutes(r.config.ResourceManager.Resources(), manager, getHooks)

	// Statics are registered after the API routes, and must stay last. A disk can
	// be published at any path, including the root, so a file on disk would other-
	// wise shadow an API route sharing its URL. Being last also means a static that
	// misses hands the request straight to fiber's not-found handler: no route
	// downstream can inherit the 404 status that filesystem.New sets before it
	// calls Next. Only the health addresses follow, which always set their status.
	r.registerStatics()
	r.registerHealth()

	return r
}

// pathIsUnderMount reports whether path is the mount itself or sits below it.
// Fiber matches a mount prefix without a path-segment boundary, so /dashboard
// would match a /dash mount.
func pathIsUnderMount(path, basePath string) bool {
	if path == "" || path == "/" {
		return false
	}

	// A mount may be written with or without a trailing slash. Both name the
	// same prefix, so normalize before comparing.
	basePath = strings.TrimSuffix(basePath, "/")
	if basePath == "" {
		return true
	}

	return path == basePath || strings.HasPrefix(path, basePath+"/")
}

func (r *RestfulResolver) registerStatics() {
	for _, staticResource := range r.config.StaticFSs {
		if staticResource.RootFS != nil {
			basePath := staticResource.BasePath
			r.server.App.Use(basePath, addFileETag, filesystem.New(filesystem.Config{
				Root:         staticResource.RootFS,
				PathPrefix:   staticResource.FSPrefix,
				NotFoundFile: staticResource.NotFoundFile,
				Next: func(c *fiber.Ctx) bool {
					return !pathIsUnderMount(c.Path(), basePath)
				},
			}))

			continue
		}

		config := staticResource.Config
		if config == nil {
			config = &fs.StaticConfig{}
		}

		var modifyResponse fiber.Handler
		var skip func(c *fiber.Ctx) bool
		compress, cacheDuration := config.Compress, config.CacheDuration
		if config.Untrusted {
			modifyResponse = neutralizeActiveContent
			skip = isThumbnailRequest(staticResource.BasePath)

			// It would store a compressed copy next to the file, which would
			// still be served after the file is deleted. The server compresses
			// the response anyway.
			compress = false

			// Windows does not delete open files. The disk retries it for a
			// second, so the server must not keep them open for longer.
			if runtime.GOOS == "windows" && cacheDuration == 0 {
				cacheDuration = 200 * time.Millisecond
			}
		}

		r.server.App.Static(staticResource.BasePath, staticResource.RootDir, fiber.Static{
			Index:         config.Index,
			Browse:        config.Browse,
			MaxAge:        config.MaxAge,
			Compress:      compress,
			ByteRange:     config.ByteRange,
			Download:      config.Download,
			CacheDuration: cacheDuration,

			ModifyResponse: modifyResponse,
			Next:           skip,
		})
	}
}

// isThumbnailRequest reports whether a request is for the stored copy of a thumbnail. The app
// only sends these itself, because the image can be deleted or its disk can be private now.
func isThumbnailRequest(basePath string) func(c *fiber.Ctx) bool {
	prefix := len(strings.Trim(basePath, "/"))
	if prefix > 0 {
		prefix++
	}

	return func(c *fiber.Ctx) bool {
		// The file server cuts off the prefix from this path, which is decoded, too.
		name := c.Context().Path()
		return fs.IsThumbnailPath(string(name[min(prefix, len(name)):]))
	}
}

// addFileETag lets clients reuse their copy of a file. Embedded files have no
// modification time, so clients would load them again every time.
func addFileETag(c *fiber.Ctx) error {
	if err := c.Next(); err != nil || c.Response().StatusCode() != http.StatusOK {
		return err
	}

	file, ok := c.Context().Response.BodyStream().(http.File)
	if !ok {
		return nil
	}

	if compressed, ok := file.(*gzipfs.File); ok {
		return sendGzipFile(c, compressed)
	}

	hash := crc32.NewIEEE()
	size, err := io.Copy(hash, file)
	if err != nil {
		return err
	}

	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}

	_, err = setFileETag(c, size, hash.Sum32())

	return err
}

// setFileETag sets the tag of a file, and reports whether the client has the same copy.
func setFileETag(c *fiber.Ctx, size int64, checksum uint32) (notModified bool, err error) {
	// The tag is weak because the response can be compressed.
	c.Set(fiber.HeaderETag, fmt.Sprintf(`W/"%x-%x"`, size, checksum))
	if !c.Fresh() {
		return false, nil
	}
	c.Response().ResetBody()

	return true, c.Status(http.StatusNotModified).Send(nil)
}

// sendGzipFile sends the stored data to clients that support gzip. For others, the file
// is decompressed while it is read.
func sendGzipFile(c *fiber.Ctx, file *gzipfs.File) error {
	stat, err := file.Stat()
	if err != nil {
		return err
	}

	c.Vary(fiber.HeaderAcceptEncoding)
	notModified, err := setFileETag(c, stat.Size(), file.Checksum())
	if err != nil || notModified || !c.Context().Request.Header.HasAcceptEncoding("gzip") {
		return err
	}

	compressed, size, err := file.Compressed()
	if err != nil {
		return err
	}
	c.Set(fiber.HeaderContentEncoding, "gzip")
	c.Response().SetBodyStream(compressed, int(size))

	return nil
}

// neutralizeActiveContent keeps browsers from running the scripts of a file. The
// file can still be used by pages, for example as an image.
func neutralizeActiveContent(c *fiber.Ctx) error {
	c.Set(fiber.HeaderXContentTypeOptions, "nosniff")

	// A response that says "not modified" has no content type.
	if fs.IsActiveContent(c.GetRespHeader(fiber.HeaderContentType)) || fs.IsPage(c.Path(), "") {
		c.Set(fiber.HeaderContentDisposition, "attachment")
		c.Set(fiber.HeaderContentSecurityPolicy, "sandbox")
	}

	return nil
}

func (r *RestfulResolver) Server() *Server {
	return r.server
}

// HTTPAdaptor returns a handler for the server of the caller.
func (r *RestfulResolver) HTTPAdaptor() (http.HandlerFunc, error) {
	return r.server.httpHandler(), nil
}

func (r *RestfulResolver) Start(address string) error {
	return r.server.Listen(address)
}

func (r *RestfulResolver) Shutdown() error {
	return r.server.Shutdown()
}

// ShutdownWithContext stops accepting connections and waits until all requests
// are finished or the context is done.
func (r *RestfulResolver) ShutdownWithContext(ctx context.Context) error {
	return r.server.ShutdownWithContext(ctx)
}

func RegisterResourceRoutes(
	resources []*fs.Resource,
	router *Router,
	getHooks func() *fs.Hooks,
) {
	var hooks *fs.Hooks

	if getHooks != nil {
		hooks = getHooks()
	}

	for _, r := range resources {
		if r.IsGroup() {
			groupPrefix := r.Name()
			if r.Meta() != nil && r.Meta().Prefix != "" {
				groupPrefix = r.Meta().Prefix
			}

			group := router.Group(groupPrefix, r)
			RegisterResourceRoutes(r.Resources(), group, getHooks)
			continue
		}

		meta := r.Meta()
		httpHandlers := []MethodData{{
			Path:    r.Name(),
			Handler: router.Get,
		}}

		if meta != nil {
			metaHandlers := CreateHTTPHandlers(router, meta)
			if len(metaHandlers) > 0 {
				httpHandlers = metaHandlers
			}

			if meta.WS != "" {
				WSResourceHandler(r, hooks, router)
			}
		}

		// Register all available methods
		for _, methodHandler := range httpHandlers {
			httpResourceHandler(r, hooks, methodHandler)
		}
	}
}

func httpResourceHandler(r *fs.Resource, hooks *fs.Hooks, methodHandler MethodData) {
	methodHandler.Handler(methodHandler.Path, func(c *Context) error {
		if err := checkForwarded(c, r); err != nil {
			return c.JSON(c.setErrorResult(fs.NewResult(nil, err)))
		}

		for _, hook := range hooks.PreResolve {
			if err := hook(c); err != nil {
				return c.JSON(c.setErrorResult(fs.NewResult(nil, err)))
			}
		}

		c.result = fs.NewResult(r.Handler()(c))
		for _, hook := range hooks.PostResolve {
			if err := hook(c); err != nil {
				c.result = fs.NewResult(nil, err)
				break
			}
		}

		if c.result.Error != nil {
			return c.JSON(c.setErrorResult(c.result))
		}

		// Check for SSE streaming - when Content-Type is text/event-stream,
		// the handler has already set up streaming via SetBodyStreamWriter,
		// so we should not write any additional body content.
		contentType, _, _ := strings.Cut(string(c.ctx.Response().Header.ContentType()), ";")
		if contentType == "text/event-stream" {
			return nil
		}

		// Send raw bytes
		bytes, ok := c.result.Data.([]byte)
		if ok {
			return c.Send(bytes)
		}

		// Send http response
		httpResponse, ok := c.result.Data.(*fs.HTTPResponse)
		if ok {
			status := httpResponse.StatusCode
			if status == 0 {
				status = fiber.StatusOK
			}

			for key, values := range httpResponse.Header {
				for i, value := range values {
					if i == 0 {
						c.ctx.Set(key, value)
					} else {
						c.ctx.Response().Header.Add(key, value)
					}
				}
			}

			c.Status(status)
			if httpResponse.File != "" {
				return sendFile(c.ctx, httpResponse.File)
			}

			if httpResponse.Content != nil {
				return sendContent(c, httpResponse.Content)
			}

			if httpResponse.Stream != nil {
				return c.ctx.SendStream(httpResponse.Stream)
			}

			return c.Send(httpResponse.Body)
		}

		return c.JSON(c.result)
	}, r)
}
