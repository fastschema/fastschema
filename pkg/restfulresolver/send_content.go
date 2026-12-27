package restfulresolver

import (
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/gofiber/fiber/v2"
)

// sendContent sends the content of a file while it is read. It answers requests for a
// part of the file and for a file that has not changed.
func sendContent(c *Context, content *fs.FileContent) error {
	ctx := c.ctx
	etag := fmt.Sprintf(`"%x-%x"`, content.ModTime.UnixNano(), content.Size)
	ctx.Set(fiber.HeaderETag, etag)
	ctx.Set(fiber.HeaderLastModified, content.ModTime.UTC().Format(http.TimeFormat))
	ctx.Set(fiber.HeaderAcceptRanges, "bytes")

	// The compress middleware would break the ranges of the file.
	ctx.Request().Header.Del(fiber.HeaderAcceptEncoding)

	if notModified(ctx, etag, content.ModTime) {
		ctx.Response().Header.Del(fiber.HeaderContentType)
		c.Status(http.StatusNotModified)
		return nil
	}

	if ctx.Method() == http.MethodHead {
		ctx.Response().SkipBody = true
		ctx.Response().Header.SetContentLength(bodySize(content.Size))
		return nil
	}

	offset, length, contentRange := int64(0), content.Size, ""
	if header := ctx.Get(fiber.HeaderRange); header != "" && rangeIsCurrent(ctx, etag, content.ModTime) {
		start, size, state := parseRange(header, content.Size)
		switch state {
		case rangeUnsatisfiable:
			ctx.Set(fiber.HeaderContentRange, fmt.Sprintf("bytes */%d", content.Size))
			ctx.Response().Header.Del(fiber.HeaderContentType)
			c.Status(http.StatusRequestedRangeNotSatisfiable)
			return nil
		case rangeValid:
			offset, length = start, size
			contentRange = fmt.Sprintf("bytes %d-%d/%d", start, start+size-1, content.Size)
		}
	}
	if length == 0 {
		return nil
	}

	// The body is read after the handler, when the context of the request is used for
	// other requests. The server closes the body, also if the client is gone.
	readContext, cancel := context.WithCancel(context.Background())
	reader, err := content.Open(readContext, offset, length)
	if err != nil {
		cancel()
		return c.contentError(err)
	}

	if contentRange != "" {
		ctx.Set(fiber.HeaderContentRange, contentRange)
		c.Status(http.StatusPartialContent)
	}
	ctx.Context().SetBodyStream(&contentReader{ReadCloser: reader, cancel: cancel}, bodySize(length))

	return nil
}

// contentError answers a request for a file that cannot be read. The reason can have the
// address of the store, so it is only for the log.
func (c *Context) contentError(err error) error {
	c.Logger().Errorf("failed to open a file: %v", err)
	header := &c.ctx.Response().Header
	header.Del(fiber.HeaderETag)
	header.Del(fiber.HeaderLastModified)
	header.Set(fiber.HeaderCacheControl, "no-store")

	if errors.Is(err, iofs.ErrNotExist) {
		return fiber.NewError(http.StatusNotFound, "file not found")
	}

	return fiber.NewError(http.StatusInternalServerError, "The file could not be read")
}

// bodySize returns -1 for a length that is too large for the platform. The body is sent
// in chunks then.
func bodySize(length int64) int {
	if length > math.MaxInt {
		return -1
	}

	return int(length)
}

type contentReader struct {
	io.ReadCloser

	cancel context.CancelFunc
}

func (r *contentReader) Close() error {
	defer r.cancel()
	return r.ReadCloser.Close()
}

// notModified reports whether the client has the current content.
func notModified(c *fiber.Ctx, etag string, modTime time.Time) bool {
	if tags := c.Get(fiber.HeaderIfNoneMatch); tags != "" {
		for tag := range strings.SplitSeq(tags, ",") {
			if tag = strings.TrimSpace(tag); tag == "*" || strings.TrimPrefix(tag, "W/") == etag {
				return true
			}
		}

		return false
	}

	since, err := http.ParseTime(c.Get(fiber.HeaderIfModifiedSince))
	return err == nil && !modTime.Truncate(time.Second).After(since)
}

// rangeIsCurrent reports whether the parts that the client already has are of the current
// content.
func rangeIsCurrent(c *fiber.Ctx, etag string, modTime time.Time) bool {
	condition := c.Get(fiber.HeaderIfRange)
	if condition == "" || condition == etag {
		return true
	}

	date, err := http.ParseTime(condition)
	return err == nil && modTime.Truncate(time.Second).Equal(date)
}

type rangeState int

const (
	rangeIgnored rangeState = iota
	rangeValid
	rangeUnsatisfiable
)

// parseRange reads a header such as "bytes=0-99", "bytes=100-" or "bytes=-100". Several
// ranges in one header are ignored, which is allowed.
func parseRange(header string, size int64) (offset, length int64, state rangeState) {
	value, ok := strings.CutPrefix(header, "bytes=")
	if !ok {
		return 0, 0, rangeIgnored
	}

	first, last, ok := strings.Cut(strings.TrimSpace(value), "-")
	if !ok || !isPosition(first) || !isPosition(last) || first+last == "" {
		return 0, 0, rangeIgnored
	}

	if first == "" {
		length = min(position(last), size)
		if length == 0 {
			return 0, 0, rangeUnsatisfiable
		}
		return size - length, length, rangeValid
	}

	offset, end := position(first), size-1
	if last != "" {
		if position(last) < offset {
			return 0, 0, rangeIgnored
		}
		end = min(position(last), end)
	}
	if offset >= size {
		return 0, 0, rangeUnsatisfiable
	}

	return offset, end - offset + 1, rangeValid
}

func isPosition(value string) bool {
	return !strings.ContainsFunc(value, func(r rune) bool { return r < '0' || r > '9' })
}

// position returns the largest number for one that is too large.
func position(digits string) int64 {
	value, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return math.MaxInt64
	}

	return value
}
