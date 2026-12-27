package thumbnail

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
)

var errPNG = errors.New("not a valid PNG")

const (
	pngHeaderSize = 8 + 8 + 13 + 4 // the signature and the first chunk
	maxEXIF       = 64 << 10
)

func readPNGHeader(content *bufio.Reader) (*header, error) {
	var data [pngHeaderSize]byte
	if _, err := io.ReadFull(content, data[:]); err != nil {
		return nil, err
	}
	if string(data[12:16]) != "IHDR" {
		return nil, errPNG
	}

	width, height := int64(binary.BigEndian.Uint32(data[16:])), int64(binary.BigEndian.Uint32(data[20:]))
	// The product of larger sides could overflow. They are refused later.
	pixels := min(width, 1<<31) * min(height, 1<<31)
	bytesPerPixel := int64(4)
	if data[24] == 16 {
		bytesPerPixel = 8
	}
	if data[28] != 0 {
		bytesPerPixel *= 2 // An interlaced image is decoded into other images first.
	}

	found, err := pngOrientation(content)
	if err != nil {
		return nil, err
	}

	return &header{
		width: width, height: height, memory: min(pixels, 1<<40) * bytesPerPixel,
		orientation: found, decode: decodePNG,
	}, nil
}

// pngOrientation reads the chunks before the pixels.
func pngOrientation(content *bufio.Reader) (orientation, error) {
	for {
		var start [8]byte
		if _, err := io.ReadFull(content, start[:]); err != nil {
			return 0, err
		}

		size, kind := int64(binary.BigEndian.Uint32(start[:])), string(start[4:])
		if kind == "IDAT" || kind == "IEND" {
			return 0, nil
		}
		if kind == "eXIf" && size <= maxEXIF {
			data := make([]byte, size)
			if _, err := io.ReadFull(content, data); err != nil {
				return 0, err
			}
			return tiffOrientation(data), nil
		}
		if _, err := io.CopyN(io.Discard, content, size+4); err != nil {
			return 0, err
		}
	}
}
