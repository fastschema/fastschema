package thumbnail

import (
	"bytes"
	"fmt"
	"image/jpeg"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// allSamplings are the sizes of the color components that the decoder accepts.
var allSamplings = [][]byte{
	{0x11, 0x11, 0x11}, {0x21, 0x11, 0x11}, {0x12, 0x11, 0x11}, {0x22, 0x11, 0x11}, {0x41, 0x11, 0x11}, {0x42, 0x11, 0x11},
	{0x22, 0x22, 0x22}, {0x22, 0x21, 0x21}, {0x22, 0x12, 0x12}, {0x42, 0x22, 0x22}, {0x42, 0x42, 0x42},
}

// The decoder converts an image with RGB colors at the end, whatever its samplings are.
func TestEstimateOfRGB(t *testing.T) {
	const width, height = 1024, 768
	for _, samplings := range allSamplings {
		for _, marker := range []byte{markerSOF0, markerSOF2} {
			name := fmt.Sprintf("%x %x", marker, samplings)
			file := &reader{ctx: t.Context(), source: sourceOf(rgbFile(marker, width, height, false, samplings...))}
			header, err := readHeader(file)
			require.NoError(t, err, name)
			used := allocated(func() { _, err = header.decode(file) })
			require.NoError(t, err, name)
			assert.LessOrEqual(t, used, uint64(header.memory)+200_000, name)
			assert.Greater(t, used, uint64(header.memory)*9/10, name)

			// Other images need less, so more of them are accepted.
			file.source = sourceOf(slices.Concat([]byte{0xff, markerSOI}, adobeSegment(1), rgbFile(marker, width, height, false, samplings...)[18:]))
			usual, err := readHeader(file)
			require.NoError(t, err, name)
			assert.Equal(t, header.memory-width*height*4, usual.memory, name)
			used = allocated(func() { _, err = usual.decode(file) })
			require.NoError(t, err, name)
			assert.LessOrEqual(t, used, uint64(usual.memory)+200_000, name)
		}
	}
}

// What decides about the colors can come after the frame header, when the memory is reserved
// already.
func TestLateRGB(t *testing.T) {
	jfif := []byte("\xff\xe0\x00\x10JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00")
	other := []byte("\xff\xe0\x00\x08JFXX\x00\x10")
	usual := grayJPEG(markerSOF0, 1000, 1000, []byte{0x22, 0x11, 0x11}, sequentialScan(0, 1, 2))
	named := bytes.Replace(usual, []byte{3, 1, 0x22, 0, 2, 0x11, 0, 3, 0x11, 0}, []byte{3, 'R', 0x22, 0, 'G', 0x11, 0, 'B', 0x11, 0}, 1)
	named = bytes.Replace(named, []byte{3, 1, 0, 2, 0, 3, 0, 0, 63, 0}, []byte{3, 'R', 0, 'G', 0, 'B', 0, 0, 63, 0}, 1)
	insert := func(file []byte, before []byte, segments ...[]byte) []byte {
		at := bytes.LastIndex(file, before)
		require.Positive(t, at)
		return slices.Insert(bytes.Clone(file), at, slices.Concat(segments...)...)
	}
	start := func(file []byte, segments ...[]byte) []byte {
		return slices.Insert(bytes.Clone(file), 2, slices.Concat(segments...)...)
	}
	scan, end := []byte{0xff, markerSOS}, []byte{0xff, markerEOI}

	for name, test := range map[string]struct {
		file    []byte
		isRGB   bool // for the decoder
		refused bool
	}{
		"adobe before the scan":     {insert(usual, scan, adobeSegment(0)), true, true},
		"adobe after the scan":      {insert(usual, end, adobeSegment(0)), true, true},
		"names and no jfif anymore": {insert(start(named, jfif), end, other), true, true},
		"names":                     {named, true, false},
		"names with jfif":           {start(named, jfif), false, false},
		"names with a late jfif":    {insert(named, scan, jfif), false, false},
		"other late segments":       {insert(start(usual, jfif), scan, other, adobeSegment(1)), false, false},
		"jfif is stronger":          {insert(start(usual, jfif), end, adobeSegment(0)), false, false},
		"a short segment":           {insert(usual, scan, []byte("\xff\xee\x00\x0dAdobe\x00\x64\x00\x00\x00\x00")), false, false},
		"changed back":              {insert(usual, scan, adobeSegment(0), adobeSegment(1)), false, false},
		// Cameras write a second image after the first one.
		"another file behind it": {append(bytes.Clone(usual), start(usual, adobeSegment(0))...), false, false},
	} {
		t.Run(name, func(t *testing.T) {
			picture, err := jpeg.Decode(bytes.NewReader(test.file))
			require.NoError(t, err)
			assert.Equal(t, test.isRGB, fmt.Sprintf("%T", picture) == "*image.RGBA", "%T", picture)

			reserved := int64(0)
			var made error
			used := allocated(func() { reserved, made = makeReserved(t, test.file, Size{Width: 10}) })
			assert.LessOrEqual(t, used, uint64(reserved)+1_500_000)
			if test.refused {
				require.ErrorIs(t, made, ErrSource)
				return
			}
			require.NoError(t, made)
		})
	}
}

// Files that usual programs write are accepted up to max_pixels.
func TestLargestUsualJPEG(t *testing.T) {
	for _, samplings := range allSamplings[:6] {
		for name, file := range map[string][]byte{
			"baseline":     grayJPEG(markerSOF0, 1000, 1000, samplings, sequentialScan(0, 1, 2)),
			"baseline rgb": rgbFile(markerSOF0, 1000, 1000, false, samplings...),
			"progressive":  progressiveFile(1000, 1000, samplings...),
		} {
			if name == "progressive" && samplings[0] == 0x11 {
				continue // It has too many coefficients, see TestCompleteFilesOverALimit.
			}
			_, err := makeReserved(t, file, Size{Width: 10})
			require.NoError(t, err, "%s %x", name, samplings)
		}
	}
}
