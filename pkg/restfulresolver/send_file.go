package restfulresolver

import (
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"
)

type sendFileKey struct{}

// sendFileHandler sends the file whose path is in the user value sendFileKey.
var sendFileHandler = sync.OnceValue(func() fasthttp.RequestHandler {
	return (&fasthttp.FS{
		AllowEmptyRoot:  true,
		AcceptByteRange: true,
		CacheDuration:   10 * time.Second,
		IndexNames:      []string{"index.html"},
		PathNotFound:    func(ctx *fasthttp.RequestCtx) { ctx.SetStatusCode(fiber.StatusNotFound) },
		PathRewrite: func(ctx *fasthttp.RequestCtx) []byte {
			path, _ := ctx.UserValue(sendFileKey{}).(string)
			return []byte(path)
		},
	}).NewRequestHandler()
})

// sendFile replaces fiber.Ctx.SendFile, which uses the path as a URL. That
// fails for a drive letter of Windows and for names with "%", "?" or "#".
func sendFile(c *fiber.Ctx, file string) error {
	path, err := filepath.Abs(file)
	if err != nil {
		return err
	}
	path = filepath.ToSlash(path)
	if strings.HasSuffix(filepath.ToSlash(file), "/") && !strings.HasSuffix(path, "/") {
		path += "/"
	}

	// The compress middleware would break the ranges of the file.
	c.Request().Header.Del(fiber.HeaderAcceptEncoding)
	status := c.Response().StatusCode()
	c.Context().SetUserValue(sendFileKey{}, path)
	sendFileHandler()(c.Context())
	c.Context().RemoveUserValue(sendFileKey{})

	sent := c.Response().StatusCode()
	if sent == fiber.StatusNotFound && status != fiber.StatusNotFound {
		return fiber.NewError(fiber.StatusNotFound, "file not found")
	}
	if sent != status && status != fiber.StatusOK {
		c.Status(status)
	}
	return nil
}
