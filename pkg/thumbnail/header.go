package thumbnail

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/png"
	"io"

	"golang.org/x/image/bmp"
)

var errFormat = errors.New("the format is not supported")

// header is what the start of a file tells about the image.
type header struct {
	width, height int64
	// memory is the largest number of bytes that the decoder needs at the same time.
	memory int64
	// tables is what a lossless WebP needs before that, together with its code tables. They
	// do not depend much on the size of the image, so they have their own limit.
	tables      int64
	orientation orientation
	decode      func(file *reader) (image.Image, error)
}

func (h *header) canvas() image.Rectangle {
	return image.Rect(0, 0, int(h.width), int(h.height))
}

// needed returns the memory for decoding.
func (h *header) needed() int64 {
	return max(h.memory, h.tables)
}

func (h *header) check(maxPixels int64) error {
	if h.width < 1 || h.height < 1 || h.width > maxSide || h.height > maxSide {
		return fmt.Errorf("%d x %d pixels", h.width, h.height)
	}
	if h.width*h.height > maxPixels {
		return fmt.Errorf("%d x %d pixels are more than %d", h.width, h.height, maxPixels)
	}
	if h.memory > maxPixels*BytesPerPixel {
		return fmt.Errorf("%d x %d pixels of this kind need %d MB", h.width, h.height, h.memory/1_000_000)
	}

	return nil
}

// readHeader reads the size of the image with own code instead of image.DecodeConfig,
// which does not tell how much memory the image needs.
func readHeader(file *reader) (*header, error) {
	stream, err := file.open(0, file.source.Size)
	if err != nil {
		return nil, err
	}
	defer func() { _ = stream.Close() }()

	content := bufio.NewReader(stream)
	start, err := content.Peek(12)
	if err != nil {
		return nil, err
	}

	switch {
	case bytes.HasPrefix(start, []byte("\xff\xd8")):
		return readJPEGHeader(content)
	case bytes.HasPrefix(start, []byte("\x89PNG\r\n\x1a\n")):
		return readPNGHeader(content)
	case bytes.HasPrefix(start, []byte("GIF87a")), bytes.HasPrefix(start, []byte("GIF89a")):
		return readGIFHeader(content)
	case bytes.HasPrefix(start, []byte("RIFF")) && bytes.HasSuffix(start, []byte("WEBP")):
		return readWebPHeader(file)
	case bytes.HasPrefix(start, []byte("BM")):
		return readBMPHeader(content)
	}

	return nil, errFormat
}

// decodeAll returns a function that decodes the whole file.
func decodeAll(decode func(io.Reader) (image.Image, error)) func(*reader) (image.Image, error) {
	return func(file *reader) (image.Image, error) {
		stream, err := file.open(0, file.source.Size)
		if err != nil {
			return nil, err
		}
		defer func() { _ = stream.Close() }()

		return decode(stream)
	}
}

var (
	decodePNG = decodeAll(png.Decode)
	// Only the first frame is read.
	decodeGIF  = decodeAll(gif.Decode)
	decodeWebP = decodeAll(readWebP)
	decodeBMP  = decodeAll(bmp.Decode)
)

// readGIFHeader uses the size of the screen, which no frame can exceed.
func readGIFHeader(content io.Reader) (*header, error) {
	var data [10]byte
	if _, err := io.ReadFull(content, data[:]); err != nil {
		return nil, err
	}

	width := int64(data[6]) | int64(data[7])<<8
	height := int64(data[8]) | int64(data[9])<<8

	// An interlaced frame is copied once.
	return &header{width: width, height: height, memory: width * height * 2, decode: decodeGIF}, nil
}

func readBMPHeader(content io.Reader) (*header, error) {
	config, err := bmp.DecodeConfig(content)
	if err != nil {
		return nil, err
	}

	width, height := int64(config.Width), int64(config.Height)
	return &header{width: width, height: height, memory: width * height * 4, decode: decodeBMP}, nil
}
