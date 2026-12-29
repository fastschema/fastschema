package thumbnail

import (
	"errors"
	"io"
)

const (
	// maxScans is far more than any encoder writes. Each scan needs some time, also in a
	// small image.
	maxScans = 500

	// scansPerPixel limits how often the scans visit the pixels of an image with
	// Limits.MaxPixels. A smaller image can have more scans. The usual encoders need up to 12
	// for the largest progressive images that the memory allows.
	scansPerPixel = 24
	// sequentialWork is how much more time a block needs if the image is not progressive,
	// because its pixels are made in each scan. Usual files have at most 4 for each pixel.
	sequentialWork = 4
	// minScanWork is for limits that are so low that the edges of an image count.
	minScanWork = 100_000

	blockPixels = 64
)

var errTooManyScans = errors.New("too many scans")

// frame is what the scans of a JPEG refer to.
type frame struct {
	components []byte  // their identifiers
	blocks     []int64 // for each component, or a higher number if a block needs more time
}

// work returns how many blocks a scan visits, also if it has no data for them.
func (f *frame) work(scan []byte) int64 {
	blocks := int64(0)
	for i := 1; i+1 < len(scan)-2; i += 2 {
		for j, component := range f.components {
			if component == scan[i] {
				blocks += f.blocks[j]
			}
		}
	}

	return blocks
}

// scanState is what the next byte of a JPEG belongs to.
type scanState int

const (
	outside scanState = iota // the data of a scan, or bytes between the segments
	inMarker
	inLength
	inSegment
)

// scanLimiter ends a JPEG whose scans need too much time: a scan can visit all blocks of an
// image with a few bytes. A read ends before the data of a scan, so that the time is
// checked for each one.
type scanLimiter struct {
	reader io.Reader
	check  func() error // whether to go on
	frame  *frame
	left   int64 // the blocks that can still be visited

	buffer [4096]byte
	unread []byte
	err    error

	scans  int
	state  scanState
	marker byte
	size   int    // the bytes of the segment that are missing
	header []byte // the header of a scan
}

func (l *scanLimiter) Read(data []byte) (int, error) {
	if err := l.check(); err != nil {
		return 0, err
	}
	if len(l.unread) == 0 && l.err == nil {
		var n int
		n, l.err = l.reader.Read(l.buffer[:])
		l.unread = l.buffer[:n]
	}
	if len(l.unread) == 0 {
		return 0, l.err
	}

	n := 0
	for n < min(len(data), len(l.unread)) {
		isScan := l.next(l.unread[n])
		n++
		if !isScan {
			continue
		}
		l.scans++
		l.left -= l.frame.work(l.header)
		if l.scans > maxScans || l.left < 0 {
			return 0, errTooManyScans
		}
		break
	}
	copy(data, l.unread[:n])
	l.unread = l.unread[n:]

	return n, nil
}

// next follows the segments like image/jpeg. It returns true after the header of a scan.
func (l *scanLimiter) next(value byte) bool {
	switch l.state {
	case outside:
		if value == 0xff {
			l.state = inMarker
		}
	case inMarker:
		switch {
		case value == 0xff:
		case value == 0, value == markerSOI, value >= markerRST0 && value <= markerRST7:
			l.state = outside
		default:
			l.state, l.marker, l.size, l.header = inLength, value, 0, l.header[:0]
		}
	case inLength:
		l.header = append(l.header, value)
		if len(l.header) < 2 {
			return false
		}
		l.size = int(l.header[0])<<8 + int(l.header[1]) - 2
		l.state, l.header = inSegment, l.header[:0]
		if l.size <= 0 {
			l.state = outside // The decoder refuses this for a scan.
		}
	case inSegment:
		if l.marker == markerSOS {
			l.header = append(l.header, value)
		}
		l.size--
		if l.size == 0 {
			l.state = outside
			return l.marker == markerSOS
		}
	}

	return false
}
