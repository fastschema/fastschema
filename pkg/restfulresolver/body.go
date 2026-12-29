package restfulresolver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"
)

// maxBodyEncodings is the number of times that a body can be compressed.
const maxBodyEncodings = 5

type bodyDecoder func(dst, src []byte, maxBodySize int) ([]byte, error)

var bodyDecoders = map[string]bodyDecoder{
	"gzip":    fasthttp.AppendGunzipBytesWithLimit,
	"br":      fasthttp.AppendUnbrotliBytesWithLimit,
	"brotli":  fasthttp.AppendUnbrotliBytesWithLimit,
	"deflate": fasthttp.AppendInflateBytesWithLimit,
}

// bodyLimit returns the largest size of a body. fasthttp also uses the default if the
// limit is negative.
func bodyLimit(app *fiber.App) int {
	if limit := app.Config().BodyLimit; limit > 0 {
		return limit
	}

	return fiber.DefaultBodyLimit
}

func bodyTooLarge(limit int64) *errors.Error {
	return errors.RequestEntityTooLarge("The request body has more than %d bytes", limit)
}

// copyBody copies the body of a request of net/http, which has the same limit as with
// the own server.
func (s *Server) copyBody(w http.ResponseWriter, r *http.Request, req *fasthttp.Request) error {
	limit := int64(bodyLimit(s.App))
	if r.ContentLength > limit {
		return bodyTooLarge(limit)
	}
	if r.Body == nil {
		return nil
	}

	n, err := io.Copy(req.BodyWriter(), http.MaxBytesReader(w, r.Body, limit))
	req.Header.SetContentLength(int(n))

	// The caller can have a smaller limit.
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return bodyTooLarge(tooLarge.Limit)
	}

	return err
}

// refuseBody answers a request whose body can not be copied.
func refuseBody(w http.ResponseWriter, err error) {
	var refused *errors.Error
	if errors.As(err, &refused) {
		if answer, err := json.Marshal(fs.NewResult(nil, refused)); err == nil {
			w.Header().Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
			w.WriteHeader(refused.Status)
			_, _ = w.Write(answer)
			return
		}
	}

	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}

// decodeBody replaces a compressed body with its content, which has the same limit
// as other bodies. The request has no Content-Encoding after that. Everything that
// reads the body must call it first, because fiber and fasthttp decompress without
// a limit.
func (c *Context) decodeBody() error {
	if c.bodyErr == nil {
		c.bodyErr = decodeBody(c.ctx)
	}

	return c.bodyErr
}

// BodyError returns the error of a body that was read before and that is too large or can
// not be decompressed. It is for code that only gets the text of the error.
func BodyError(c context.Context) error {
	if c, ok := c.(*Context); ok {
		return c.bodyErr
	}

	return nil
}

func decodeBody(c *fiber.Ctx) error {
	req := c.Request()
	headers := req.Header.PeekAll(fiber.HeaderContentEncoding)
	if len(headers) == 0 {
		return nil
	}

	var encodings []string
	for _, header := range headers {
		for encoding := range strings.SplitSeq(string(header), ",") {
			encoding = strings.ToLower(strings.TrimSpace(encoding))
			if encoding != "" && encoding != "identity" {
				encodings = append(encodings, encoding)
			}
		}
	}

	if len(encodings) > maxBodyEncodings {
		return errors.UnsupportedMediaType("The request body has more than %d encodings", maxBodyEncodings)
	}

	decoders := make([]bodyDecoder, 0, len(encodings))
	for _, encoding := range encodings {
		decoder, ok := bodyDecoders[encoding]
		if !ok && len(encodings) == 1 {
			// Some clients send the name of a charset for plain data.
			return nil
		}
		if !ok {
			return errors.UnsupportedMediaType("The request body has an unsupported encoding")
		}
		decoders = append(decoders, decoder)
	}

	limit := bodyLimit(c.App())
	body := req.Body()
	for _, decode := range decoders {
		var err error
		if body, err = decode(nil, body, limit); err != nil {
			if errors.Is(err, fasthttp.ErrBodyTooLarge) {
				return bodyTooLarge(int64(limit))
			}
			return errors.BadRequest("The request body can not be decompressed")
		}
	}

	if len(decoders) > 0 {
		// The old body may still be in use. SetBody would overwrite it.
		req.SwapBody(body)
		req.Header.SetContentLength(len(body))
	}
	req.Header.Del(fiber.HeaderContentEncoding)

	return nil
}
