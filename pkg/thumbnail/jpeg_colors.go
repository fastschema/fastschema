package thumbnail

import "bytes"

const (
	markerAPP0  = 0xe0
	markerAPP14 = 0xee
)

// jpegColors has what tells the decoder if the colors of an image are RGB. It converts such
// an image at the end, for which it needs more memory.
type jpegColors struct {
	isJFIF, isAdobe bool
	transform       byte
}

// colorSegmentSize is how much of a segment the decoder uses.
const colorSegmentSize = 12

// read uses a segment like image/jpeg. A later segment replaces an earlier one.
func (c *jpegColors) read(marker byte, segment []byte) {
	switch {
	case marker == markerAPP0 && len(segment) >= 5:
		c.isJFIF = bytes.HasPrefix(segment, []byte("JFIF\x00"))
	case marker == markerAPP14 && len(segment) >= colorSegmentSize && bytes.HasPrefix(segment, []byte("Adobe")):
		c.isAdobe, c.transform = true, segment[colorSegmentSize-1]
	}
}

func (c *jpegColors) isRGB(components []byte) bool {
	if len(components) != 3 || c.isJFIF {
		return false
	}

	return c.isAdobe && c.transform == 0 || string(components) == "RGB"
}
