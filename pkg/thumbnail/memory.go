package thumbnail

const (
	// stripHeight is how many rows are converted at the same time, see resize.
	stripHeight = 16
	// usualSide is used for a missing side of a size. Only a very long image needs more.
	usualSide = 4096
)

// MaxMemory returns the largest number of bytes that decoding an image can need. An image
// that needs more is refused before it is decoded.
func (l Limits) MaxMemory() int64 {
	// While its code tables are needed, a lossless WebP has 4.75 bytes for each pixel.
	return max(l.MaxPixels*BytesPerPixel, l.MaxPixels*5+(maxCodeTables+1)*codeTableSize)
}

// OutputMemory returns the largest number of bytes that a thumbnail of a size can need,
// besides the memory for decoding the image.
func OutputMemory(size Size) int64 {
	width, height := int64(size.Width), int64(size.Height)
	if width == 0 {
		width = usualSide
	}
	if height == 0 {
		height = usualSide
	}

	return outputMemory(width*height, maxSide, maxSide, true)
}

func (h *header) outputMemory(size Size) int64 {
	p := place(h.canvas(), h.orientation.size(size))
	return outputMemory(int64(p.width)*int64(p.height), h.width, h.height, h.orientation > 1)
}

func outputMemory(pixels, sourceWidth, sourceHeight int64, isTurned bool) int64 {
	// The picture, and the encoded file in a buffer that has to grow.
	bytesPerPixel := int64(4 + 8)
	if isTurned {
		bytesPerPixel += 4
	}

	// The strip, and the shares of the columns and rows.
	return pixels*bytesPerPixel + sourceWidth*(stripHeight*4+32) + sourceHeight*32
}
