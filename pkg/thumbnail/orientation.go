package thumbnail

import (
	"bytes"
	"encoding/binary"
	"image"
)

// orientation is the value of the EXIF tag, from 1 to 8. Others mean that nothing has to
// be changed.
type orientation uint16

const (
	orientationTag = 0x0112
	typeShort      = 3
)

// exifOrientation reads the orientation from the APP1 segment of a JPEG.
func exifOrientation(segment []byte) orientation {
	data, ok := bytes.CutPrefix(segment, []byte("Exif\x00\x00"))
	if !ok {
		return 0
	}

	return tiffOrientation(data)
}

// tiffOrientation reads the orientation from EXIF data, which is a TIFF file. It is 0 for
// data that is not valid.
func tiffOrientation(data []byte) orientation {
	if len(data) < 8 {
		return 0
	}

	var order binary.ByteOrder
	switch string(data[:4]) {
	case "II*\x00":
		order = binary.LittleEndian
	case "MM\x00*":
		order = binary.BigEndian
	default:
		return 0
	}

	offset := int64(order.Uint32(data[4:]))
	if offset+2 > int64(len(data)) {
		return 0
	}
	entries := data[offset+2:]
	for range order.Uint16(data[offset:]) {
		if len(entries) < 12 {
			return 0
		}
		if order.Uint16(entries) == orientationTag {
			value := orientation(order.Uint16(entries[8:]))
			if order.Uint16(entries[2:]) != typeShort || value > 8 {
				return 0
			}
			return value
		}
		entries = entries[12:]
	}

	return 0
}

// swapsSides reports whether the image is turned by 90 or 270 degrees.
func (o orientation) swapsSides() bool {
	return o >= 5
}

// size returns the size to use before the image is turned.
func (o orientation) size(size Size) Size {
	if o.swapsSides() {
		size.Width, size.Height = size.Height, size.Width
	}

	return size
}

// apply turns a picture upright.
func (o orientation) apply(picture *image.RGBA) *image.RGBA {
	if o < 2 {
		return picture
	}

	width, height := picture.Rect.Dx(), picture.Rect.Dy()
	bounds := picture.Rect
	if o.swapsSides() {
		bounds = image.Rect(0, 0, height, width)
	}
	turned := image.NewRGBA(bounds)
	for y := range height {
		for x := range width {
			newX, newY := x, y
			switch o {
			case 2:
				newX = width - 1 - x
			case 3:
				newX, newY = width-1-x, height-1-y
			case 4:
				newY = height - 1 - y
			case 5:
				newX, newY = y, x
			case 6:
				newX, newY = height-1-y, x
			case 7:
				newX, newY = height-1-y, width-1-x
			case 8:
				newX, newY = y, width-1-x
			}
			copy(turned.Pix[turned.PixOffset(newX, newY):][:4], picture.Pix[picture.PixOffset(x, y):][:4])
		}
	}

	return turned
}
