// Package thumbnail makes small versions of images. The images come from users, so it
// checks the header of a file before it decodes anything: the memory for an image has a
// limit, whatever the file says or contains.
package thumbnail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"time"
)

const (
	// BytesPerPixel is how much memory the decoder can use for each pixel of
	// Limits.MaxPixels. Most images need 2 to 4 bytes per pixel. Progressive JPEG,
	// interlaced PNG and images with 16 bits need more, so they can have fewer pixels.
	BytesPerPixel = 12

	// maxSide is the limit of JPEG and GIF. The buffers for a row depend on it.
	maxSide = 65535

	jpegQuality = 82
)

// ErrSource means that the source cannot have thumbnails. It is wrapped with the reason.
var ErrSource = errors.New("the image cannot be decoded")

// ErrSize means that only a smaller size of the source is possible.
var ErrSize = errors.New("the thumbnail needs too much memory")

// Source is a stored file.
type Source struct {
	Size int64
	Open func(ctx context.Context, offset, length int64) (io.ReadCloser, error)
}

// Limits protect the app from images that are too large.
type Limits struct {
	MaxPixels int64
	MaxBytes  int64
	Timeout   time.Duration // for reading and decoding, and for encoding the thumbnail

	// Reserve waits until the app has the memory for an image, and returns a function that
	// gives it back. It gets at most MaxMemory and OutputMemory of the size. It is optional.
	Reserve func(ctx context.Context, bytes int64) (release func(), err error)
}

// Size is the largest size of a thumbnail.
type Size struct {
	Width  int // 0 for any width
	Height int // 0 for any height
	Cover  bool
}

// Thumbnail is an encoded image without any metadata.
type Thumbnail struct {
	Type    string // image/jpeg or image/png
	Content []byte
}

// Make returns a thumbnail of the source. The format of the source is detected from its
// content.
func Make(ctx context.Context, source Source, size Size, limits Limits) (_ *Thumbnail, err error) {
	if source.Size <= 0 || source.Size > limits.MaxBytes {
		return nil, fmt.Errorf("%w: the file has %d bytes", ErrSource, source.Size)
	}

	headerCtx, cancel := context.WithTimeout(ctx, limits.Timeout)
	defer cancel()
	file := &reader{ctx: headerCtx, source: source, maxPixels: limits.MaxPixels}

	// The decoders are made for untrusted files, but a panic would end the whole app.
	defer func() {
		if reason := recover(); reason != nil {
			err = fmt.Errorf("%w: %v", ErrSource, reason)
		}
		if err != nil && file.err != nil {
			err = file.err // The decoder failed because the file could not be read.
		}
	}()

	header, err := readHeader(file)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSource, err)
	}
	if err := header.check(limits.MaxPixels); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSource, err)
	}

	memory := header.needed() + header.outputMemory(size)
	if memory > limits.MaxMemory()+OutputMemory(size) {
		return nil, fmt.Errorf("%w: %d MB", ErrSize, memory/1_000_000)
	}
	if limits.Reserve != nil {
		release, err := limits.Reserve(ctx, memory)
		if err != nil {
			return nil, err
		}
		defer release()
	}

	// The time to wait for the memory does not count.
	decodeCtx, cancel := context.WithTimeout(ctx, limits.Timeout)
	defer cancel()
	file.ctx = decodeCtx
	decoded, err := header.decode(file)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSource, err)
	}
	// Some decoders read all of the file first, and do not notice the end of the time.
	if err := file.check(); err != nil {
		return nil, err
	}

	return encode(file, header.orientation.apply(resize(decoded, header.canvas(), header.orientation.size(size))))
}

// timedBuffer ends an encoder when the time is over.
type timedBuffer struct {
	bytes.Buffer

	file *reader
}

func (b *timedBuffer) Write(data []byte) (int, error) {
	if err := b.file.check(); err != nil {
		return 0, err
	}

	return b.Buffer.Write(data)
}

func encode(file *reader, picture *image.RGBA) (*Thumbnail, error) {
	content, thumbnail := &timedBuffer{file: file}, &Thumbnail{Type: "image/jpeg"}
	var err error
	if picture.Opaque() {
		err = jpeg.Encode(content, picture, &jpeg.Options{Quality: jpegQuality})
	} else {
		thumbnail.Type = "image/png"
		err = png.Encode(content, picture)
	}
	thumbnail.Content = content.Bytes()

	return thumbnail, err
}
