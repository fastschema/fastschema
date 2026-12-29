package thumbnail

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"math"

	"golang.org/x/image/webp"
)

var errWebP = errors.New("not a valid WebP")

const (
	webpHeaderSize  = 12 // "RIFF", the size of the rest, "WEBP"
	chunkHeaderSize = 8
	frameHeaderSize = 16
	// maxChunks is how many chunks are read to find the image or the EXIF data. Usual
	// files have at most two before the image and two after it.
	maxChunks = 16
)

// chunk is a part of a WebP file.
type chunk struct {
	kind         string
	offset, size int64 // of the data
}

func (c chunk) end() int64 {
	return c.offset + c.size + c.size&1
}

func readChunk(file *reader, offset, limit int64) (chunk, error) {
	var data [chunkHeaderSize]byte
	if err := file.readAt(data[:], offset); err != nil {
		return chunk{}, err
	}

	c := chunk{kind: string(data[:4]), offset: offset + chunkHeaderSize, size: int64(binary.LittleEndian.Uint32(data[4:]))}
	// The decoder allocates memory for the size that the file claims.
	if c.offset+c.size > limit {
		return chunk{}, io.ErrUnexpectedEOF
	}

	return c, nil
}

func newWebPHeader(width, height int64) (*header, error) {
	header, err := newHeader(width, height)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errWebP, err)
	}

	return header, nil
}

// readWebPHeader finds the chunk with the image. For an animation, that is the one of the
// first frame.
func readWebPHeader(file *reader) (*header, error) {
	var start [webpHeaderSize]byte
	if err := file.readAt(start[:], 0); err != nil {
		return nil, err
	}
	limit := int64(binary.LittleEndian.Uint32(start[4:])) + chunkHeaderSize
	if limit > file.source.Size {
		return nil, io.ErrUnexpectedEOF
	}

	var canvas *header
	hasAlpha, hasEXIF, offset := false, false, int64(webpHeaderSize)
	for range maxChunks {
		c, err := readChunk(file, offset, limit)
		if err != nil {
			return nil, err
		}

		switch c.kind {
		case "VP8X":
			var data [10]byte
			if canvas != nil || c.size != int64(len(data)) {
				return nil, errWebP
			}
			if err := file.readAt(data[:], c.offset); err != nil {
				return nil, err
			}
			var err error
			if canvas, err = newWebPHeader(uint24(data[4:])+1, uint24(data[7:])+1); err != nil {
				return nil, err
			}
			hasAlpha, hasEXIF = data[0]&(1<<4) != 0, data[0]&(1<<3) != 0
		case "ALPH", "VP8 ", "VP8L":
			found, err := readImageChunk(file, c, limit)
			if err != nil {
				return nil, err
			}
			// The decoder uses the canvas for the transparency, and only looks at the size of
			// the image after that.
			if canvas != nil && (found.width != canvas.width || found.height != canvas.height) {
				return nil, errWebP
			}
			if c.kind == "ALPH" && !hasAlpha {
				return nil, errWebP
			}
			found.decode = decodeWebP
			if hasEXIF {
				found.orientation = webpOrientation(file, c.end(), limit)
			}
			return found, nil
		case "ANMF":
			if canvas == nil {
				return nil, errWebP
			}
			if err := readFirstFrame(file, c, canvas); err != nil {
				return nil, err
			}
			if hasEXIF {
				canvas.orientation = webpOrientation(file, c.end(), limit)
			}
			return canvas, nil
		}
		offset = c.end()
	}

	return nil, errWebP
}

// readImageChunk reads the size from the data of the image itself.
func readImageChunk(file *reader, c chunk, limit int64) (*header, error) {
	hasAlpha, alphaSize := c.kind == "ALPH", c.size
	if hasAlpha {
		var err error
		if c, err = readChunk(file, c.end(), limit); err != nil {
			return nil, err
		}
		if c.kind != "VP8 " {
			return nil, errWebP
		}
	}

	var data [10]byte
	if c.kind == "VP8L" {
		if err := file.readAt(data[:5], c.offset); err != nil {
			return nil, err
		}
		sides := int64(binary.LittleEndian.Uint32(data[1:]))
		found, err := newWebPHeader(sides&0x3fff+1, sides>>14&0x3fff+1)
		if err != nil {
			return nil, err
		}
		found.memory, found.tables = losslessMemory(found.width, found.height, c.size)
		return found, nil
	}
	if c.kind != "VP8 " {
		return nil, errWebP
	}
	if err := file.readAt(data[:], c.offset); err != nil {
		return nil, err
	}

	width := int64(binary.LittleEndian.Uint16(data[6:]) & 0x3fff)
	height := int64(binary.LittleEndian.Uint16(data[8:]) & 0x3fff)
	found, err := newWebPHeader(width, height)
	if err != nil {
		return nil, err
	}
	firstPartition := uint24(data[:]) >> 5 // The decoder does not compare it with the size of the chunk.
	found.memory = lossyMemory(width, height) + firstPartition + c.size
	if hasAlpha {
		// The transparency is an image like VP8L, which is copied at the end.
		memory, tables := losslessMemory(width, height, alphaSize)
		found.memory += memory + width*height
		found.tables = tables
	}

	return found, nil
}

// lossyMemory is for whole blocks of 16 pixels, and what the decoder keeps for each of them.
func lossyMemory(width, height int64) int64 {
	const blockSize = 16*16*3/2 + 4 + 8
	return (width + 15) / 16 * ((height + 15) / 16) * blockSize
}

const (
	// maxCodeTables is how many groups of code tables the decoder accepts. Each tile of 4 x 4
	// pixels can have its own group.
	maxCodeTables = 2600
	// codeTableSize is the largest size of a group.
	codeTableSize = 57_500
	// codeTableRatio is how much larger the tables are than their data. This is a group of
	// 2700 bytes for 20 bits.
	codeTableRatio = 1100
)

// losslessMemory returns the memory for the pixels, and what is needed before that together
// with the tables.
func losslessMemory(width, height, size int64) (memory, tables int64) {
	tiles := (width + 3) / 4 * ((height + 3) / 4)
	// Two transformations and the numbers of the tables have 4 bytes for each tile.
	pixels := width*height*4 + tiles*12 + codeTableSize
	// Up to 16 colors are two or more pixels in one, which are then copied to an image.
	memory = pixels + (width+1)/2*height*4

	return memory, pixels + min(min(tiles, maxCodeTables)*codeTableSize, size*codeTableRatio)
}

// readWebP decodes an image, or the frame of an animation.
func readWebP(content io.Reader) (image.Image, error) {
	picture, err := webp.Decode(content)
	if err != nil {
		return nil, err
	}

	switch picture := picture.(type) {
	case *image.YCbCr:
		toFullRange(picture)
	case *image.NYCbCrA:
		toFullRange(&picture.YCbCr)
	}

	return picture, nil
}

// toFullRange changes the colors of a lossy WebP, which are from 16 to 235 or 240, to those
// of a JPEG. The image package only knows these.
func toFullRange(picture *image.YCbCr) {
	var luma, chroma [256]uint8
	for i := range 256 {
		luma[i] = uint8(min(max(math.Round(float64(i-16)*255/219), 0), 255))
		chroma[i] = uint8(min(max(math.Round(float64(i-128)*255/224)+128, 0), 255))
	}
	for i, value := range picture.Y {
		picture.Y[i] = luma[value]
	}
	for _, plane := range [][]uint8{picture.Cb, picture.Cr} {
		for i, value := range plane {
			plane[i] = chroma[value]
		}
	}
}

// readFirstFrame completes the header of an animation.
func readFirstFrame(file *reader, frame chunk, canvas *header) error {
	var data [frameHeaderSize]byte
	if frame.size < frameHeaderSize {
		return errWebP
	}
	if err := file.readAt(data[:], frame.offset); err != nil {
		return err
	}
	position := image.Pt(int(2*uint24(data[0:])), int(2*uint24(data[3:])))
	limit := frame.offset + frame.size
	first, err := readChunk(file, frame.offset+frameHeaderSize, limit)
	if err != nil {
		return err
	}
	found, err := readImageChunk(file, first, limit)
	if err != nil {
		return err
	}
	if int64(position.X)+found.width > canvas.width || int64(position.Y)+found.height > canvas.height {
		return errWebP
	}

	canvas.memory, canvas.tables = found.memory, found.tables
	canvas.decode = func(file *reader) (image.Image, error) {
		offset, size := frame.offset+frameHeaderSize, frame.size-frameHeaderSize
		start, err := frameFile(found, first.kind == "ALPH", size)
		if err != nil {
			return nil, err
		}
		stream, err := file.open(offset, size)
		if err != nil {
			return nil, err
		}
		defer func() { _ = stream.Close() }()

		// The decoder knows no animations, so it gets the frame as a file.
		picture, err := readWebP(io.MultiReader(start, stream))
		if err != nil {
			return nil, err
		}

		return moved(picture, position), nil
	}

	return nil
}

// moved returns the image at another position of the canvas. The coordinates are even, so
// this is also right for the colors, which have half the size.
func moved(picture image.Image, position image.Point) image.Image {
	switch picture := picture.(type) {
	case *image.YCbCr:
		picture.Rect = picture.Rect.Add(position)
	case *image.NYCbCrA:
		picture.Rect = picture.Rect.Add(position)
	case *image.NRGBA:
		picture.Rect = picture.Rect.Add(position)
	}

	return picture
}

// frameFile returns the start of a file whose other chunks have the given size.
func frameFile(frame *header, hasAlpha bool, size int64) (io.Reader, error) {
	if err := checkSides(frame.width, frame.height); err != nil {
		return nil, err
	}

	const extendedSize = 10
	size += size & 1
	file := []byte("RIFF")
	file = binary.LittleEndian.AppendUint32(file, uint32(4+chunkHeaderSize+extendedSize+size))
	file = append(file, "WEBPVP8X"...)
	file = binary.LittleEndian.AppendUint32(file, extendedSize)
	flags := uint32(0)
	if hasAlpha {
		flags = 1 << 4
	}
	file = binary.LittleEndian.AppendUint32(file, flags)
	width, height := frame.width-1, frame.height-1
	file = append(file, byte(width), byte(width>>8), byte(width>>16), byte(height), byte(height>>8), byte(height>>16))

	return bytes.NewReader(file), nil
}

// webpOrientation reads the EXIF data after the image. It is not needed to show the image,
// so errors are ignored.
func webpOrientation(file *reader, offset, limit int64) orientation {
	for range maxChunks {
		c, err := readChunk(file, offset, limit)
		if err != nil {
			return 0
		}
		if c.kind == "EXIF" && c.size <= maxEXIF {
			data := make([]byte, c.size)
			if err := file.readAt(data, c.offset); err != nil {
				return 0
			}
			// Some programs write the start of the JPEG segment, too.
			return tiffOrientation(bytes.TrimPrefix(data, []byte("Exif\x00\x00")))
		}
		offset = c.end()
	}

	return 0
}

func uint24(data []byte) int64 {
	return int64(data[0]) | int64(data[1])<<8 | int64(data[2])<<16
}
