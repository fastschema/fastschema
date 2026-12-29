package restfulresolver

import (
	"strings"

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

// decodeBody replaces a compressed body with its content, which has the same limit
// as other bodies. The request has no Content-Encoding after that. Everything that
// reads the body must call it first, because fiber and fasthttp decompress without
// a limit.
func (c *Context) decodeBody() error {
	req := c.ctx.Request()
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

	limit := c.ctx.App().Config().BodyLimit
	if limit <= 0 {
		limit = fiber.DefaultBodyLimit
	}

	body := req.Body()
	for _, decode := range decoders {
		var err error
		if body, err = decode(nil, body, limit); err != nil {
			if errors.Is(err, fasthttp.ErrBodyTooLarge) {
				return errors.RequestEntityTooLarge("The request body has more than %d bytes", limit)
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
