package thumbnail

import (
	"bufio"
	"encoding/binary"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"math"
)

const (
	markerSOF0 = 0xc0
	markerSOF2 = 0xc2
	markerRST0 = 0xd0
	markerRST7 = 0xd7
	markerSOI  = 0xd8
	markerEOI  = 0xd9
	markerSOS  = 0xda
	markerAPP1 = 0xe1
)

var errJPEG = errors.New("not a valid JPEG")

// readJPEGHeader reads the segments up to the frame header in the same way as image/jpeg,
// which refuses a file with a second frame header.
func readJPEGHeader(content *bufio.Reader) (*header, error) {
	if _, err := content.Discard(2); err != nil {
		return nil, err
	}

	found, colors := orientation(0), jpegColors{}
	for {
		marker, err := nextMarker(content)
		if err != nil {
			return nil, err
		}
		if marker == markerEOI || marker == markerSOS {
			return nil, errJPEG
		}

		var length [2]byte
		if _, err := io.ReadFull(content, length[:]); err != nil {
			return nil, err
		}
		size := int(binary.BigEndian.Uint16(length[:])) - 2
		if size < 0 {
			return nil, errJPEG
		}

		isFrame := marker >= markerSOF0 && marker <= markerSOF2
		isColors := marker == markerAPP0 || marker == markerAPP14
		if !isFrame && !isColors && (marker != markerAPP1 || found != 0) {
			if _, err := content.Discard(size); err != nil {
				return nil, err
			}
			continue
		}

		segment := make([]byte, size)
		if _, err := io.ReadFull(content, segment); err != nil {
			return nil, err
		}
		switch {
		case isFrame:
			header, err := parseFrame(segment, marker == markerSOF2, colors)
			if err == nil {
				header.orientation = found
			}
			return header, err
		case isColors:
			colors.read(marker, segment)
		default:
			found = exifOrientation(segment)
		}
	}
}

func nextMarker(content *bufio.Reader) (byte, error) {
	for {
		value, err := content.ReadByte()
		if err != nil {
			return 0, err
		}
		if value != 0xff {
			continue
		}
		for value == 0xff {
			if value, err = content.ReadByte(); err != nil {
				return 0, err
			}
		}
		if value != 0 && (value < markerRST0 || value > markerRST7) {
			return value, nil
		}
	}
}

// parseFrame computes the memory for the samples of all components, and for a progressive
// image also for their coefficients, which have 4 bytes each.
func parseFrame(segment []byte, progressive bool, colors jpegColors) (*header, error) {
	if len(segment) < 6 {
		return nil, errJPEG
	}
	height := int64(binary.BigEndian.Uint16(segment[1:]))
	width := int64(binary.BigEndian.Uint16(segment[3:]))
	components := int(segment[5])
	if components < 1 || components > 4 || len(segment) != 6+3*components {
		return nil, errJPEG
	}
	header, err := newHeader(width, height)
	if err != nil {
		return nil, err
	}

	layout := &frame{}
	var maxH, maxV, blocks int64
	for i := range components {
		h, v := int64(segment[7+3*i]>>4), int64(segment[7+3*i]&15)
		if h < 1 || h > 4 || v < 1 || v > 4 {
			return nil, errJPEG
		}
		if components == 1 {
			h, v = 1, 1
		}
		maxH, maxV, blocks = max(maxH, h), max(maxV, v), blocks+h*v
		layout.components = append(layout.components, segment[6+3*i])
		layout.blocks = append(layout.blocks, h*v)
	}

	units := ((width + 8*maxH - 1) / (8 * maxH)) * ((height + 8*maxV - 1) / (8 * maxV))
	for i := range layout.blocks {
		layout.blocks[i] *= units
		if !progressive {
			layout.blocks[i] *= sequentialWork
		}
	}
	header.memory = units * blocks * blockPixels
	if progressive {
		header.memory *= 5
	}
	// CMYK and RGB are converted at the end.
	layout.isRGB = colors.isRGB(layout.components)
	if components == 4 || layout.isRGB {
		header.memory += width * height * 4
	}
	header.decode = layout.decode

	return header, nil
}

func (f *frame) decode(file *reader) (image.Image, error) {
	limiter := &scanLimiter{check: file.check, frame: f, left: math.MaxInt64}
	if file.maxPixels > 0 {
		limiter.left = file.maxPixels/blockPixels*scansPerPixel + minScanWork
	}

	return decodeAll(func(content io.Reader) (image.Image, error) {
		limiter.reader = content
		return jpeg.Decode(limiter)
	})(file)
}
