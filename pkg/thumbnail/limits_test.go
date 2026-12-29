package thumbnail

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/color/palette"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requireRefused also checks that nothing was decoded.
func requireRefused(t *testing.T, content []byte, limits Limits) error {
	t.Helper()
	var err error
	used := allocated(func() {
		_, err = Make(t.Context(), sourceOf(content), Size{Width: 10}, limits)
	})
	require.ErrorIs(t, err, ErrSource)
	assert.Less(t, used, uint64(1<<20))
	return err
}

// The decoder uses the canvas for the transparency before it compares it with the image.
func TestWebPCanvasAndImageMustBeEqual(t *testing.T) {
	lossy := webpChunk("VP8 ", fromBase64(t, lossyWebP)[20:])
	packed := webpChunk("ALPH", append([]byte{1}, solidVP8L(1, 1, red)[5:]...))
	plain := webpChunk("ALPH", append([]byte{0}, make([]byte, 48*32)...))
	lossless := webpChunk("VP8L", solidVP8L(900, 900, red))
	for name, content := range map[string][]byte{
		"packed transparency":         riff(vp8x(1<<4, 4096, 4096), packed, lossy),
		"plain transparency":          riff(vp8x(1<<4, 4096, 4096), plain, lossy),
		"wide canvas":                 riff(vp8x(1<<4, 48*2000, 32), packed, lossy),
		"high canvas":                 riff(vp8x(1<<4, 48, 32*2000), plain, lossy),
		"opaque":                      riff(vp8x(0, 4096, 4096), lossy),
		"lossless":                    riff(vp8x(0, 901, 900), lossless),
		"no canvas":                   riff(packed, lossy),
		"canvas after transparency":   riff(packed, vp8x(1<<4, 4096, 4096), lossy),
		"two canvases":                riff(vp8x(1<<4, 48, 32), vp8x(1<<4, 4096, 4096), packed, lossy),
		"canvas after a chunk":        riff(webpChunk("ABCD", nil), vp8x(1<<4, 4096, 4096), packed, lossy),
		"transparency not announced":  riff(vp8x(0, 48, 32), packed, lossy),
		"transparency of lossless":    riff(vp8x(1<<4, 900, 900), packed, lossless),
		"frame with that":             riff(vp8x(1<<1|1<<4, 900, 900), animationFrame(0, 0, 900, 900, append(bytes.Clone(packed), lossless...))),
		"frame with a canvas":         riff(vp8x(1<<1|1<<4, 48, 32), animationFrame(0, 0, 48, 32, append(vp8x(1<<4, 4096, 4096), append(bytes.Clone(packed), lossy...)...))),
		"frame without a width":       frameWithSides(0, 4),
		"frame without a height":      frameWithSides(4, 0),
		"frame without sides":         frameWithSides(0, 0),
		"canvas between in the frame": riff(vp8x(1<<1|1<<4, 48, 32), animationFrame(0, 0, 48, 32, append(append(bytes.Clone(packed), vp8x(1<<4, 4096, 4096)...), lossy...))),
	} {
		t.Run(name, func(t *testing.T) { require.ErrorIs(t, requireRefused(t, content, testLimits), errWebP) })
	}

	// The size of the frame in the header of the frame is not used by anything.
	result, _ := makeThumbnail(t, riff(vp8x(1<<1|1<<4, 48, 32), animationFrame(0, 0, 9000, 9000, append(bytes.Clone(packed), lossy...))), Size{Width: 24})
	assert.Equal(t, image.Pt(24, 16), result.Bounds().Size())
}

// The start that is made for the decoder must not have a size that nobody checked.
func TestStartOfFrameFile(t *testing.T) {
	for _, sides := range [][2]int64{{0, 32}, {48, 0}, {-1, 32}, {48, maxSide + 1}} {
		_, err := frameFile(&header{width: sides[0], height: sides[1]}, true, 100)
		require.Error(t, err, sides)
	}
	_, err := frameFile(&header{width: 1, height: maxSide}, true, 100)
	require.NoError(t, err)
}

func TestWebPSizesAreCompared(t *testing.T) {
	lossy := fromBase64(t, lossyWebP)
	require.ErrorIs(t, requireRefused(t, lying(lossy, 4, 0xfffffff0), testLimits), io.ErrUnexpectedEOF)
	require.ErrorIs(t, requireRefused(t, lying(lossy, 16, 0x7ffffff0), testLimits), io.ErrUnexpectedEOF)
	require.ErrorIs(t, requireRefused(t, lying(lossy, 16, uint32(len(lossy))), testLimits), io.ErrUnexpectedEOF)
}

// Each file is a bit too large for one of the limits, and is allowed if that one is a bit higher.
func TestCompleteFilesOverALimit(t *testing.T) {
	paletted := image.NewPaletted(image.Rect(0, 0, 1010, 1000), palette.Plan9)
	for name, content := range map[string][]byte{
		"png":  encodePNG(t, halves(1010, 1000)),
		"jpeg": encodeJPEG(t, halves(1010, 1000)),
		"gif":  encodeGIF(t, image.Pt(1010, 1000), paletted),
		"webp": riff(webpChunk("VP8 ", plainVP8(1010, 1000))),
		// These have fewer pixels, but need more memory.
		"progressive jpeg":  progressiveFile(904, 904, 0x11, 0x11, 0x11),
		"progressive rgb":   rgbFile(markerSOF2, 808, 808, false, 0x11, 0x11, 0x11),
		"progressive cmyk":  progressiveFile(720, 720, 0x11, 0x11, 0x11, 0x11),
		"interlaced 16 bit": blackPNG(t, 870, 870, 16, 6),
	} {
		t.Run(name, func(t *testing.T) {
			requireRefused(t, content, testLimits)
			higher := testLimits
			higher.MaxPixels = 1_100_000
			_, err := Make(t.Context(), sourceOf(content), Size{Width: 10}, higher)
			require.NoError(t, err)
		})
	}

	// The size of the EXIF data is what the file says.
	content := append(pngStart(10, 10, 8, 6, 0), pngChunk("eXIf", nil)...)
	copy(content[33:], []byte{1, 0, 0, 0})
	requireRefused(t, content, testLimits)
}

// The estimate must be right for each kind of image. The allowance is for the buffers of the
// decoders, and is too small to hide a wrong estimate of images of this size.
func TestEstimateOfEachKind(t *testing.T) {
	const width, height = 1000, 800
	paletted := image.NewPaletted(image.Rect(0, 0, width, height), palette.Plan9)
	clear, canvas := color.NRGBA{1, 2, 3, 4}, vp8x(1<<4, width, height)
	alpha := append([]byte{1}, solidVP8L(width, height, clear)[5:]...)
	packedAlpha := append([]byte{1}, packedVP8L(width, height, clear)[5:]...)
	plainAlpha := make([]byte, 1+width*height)
	lossy := webpChunk("VP8 ", plainVP8(width, height))
	for name, content := range map[string][]byte{
		"jpeg cmyk":              grayJPEG(markerSOF0, width, height, []byte{0x11, 0x11, 0x11, 0x11}, sequentialScan(0, 1, 2, 3)),
		"jpeg 4:4:4":             grayJPEG(markerSOF0, width, height, []byte{0x11, 0x11, 0x11}, sequentialScan(0, 1, 2)),
		"progressive 4:4:4":      progressiveFile(width, height, 0x11, 0x11, 0x11),
		"progressive 4:2:0":      progressiveFile(width, height, 0x22, 0x11, 0x11),
		"progressive cmyk":       progressiveFile(width, height, 0x11, 0x11, 0x11, 0x11),
		"progressive gray":       progressiveFile(width, height, 0x11),
		"interlaced png":         blackPNG(t, width, height, 8, 6),
		"interlaced 16 bit":      blackPNG(t, width, height, 16, 6),
		"interlaced gif":         interlacedGIF(t, paletted),
		"lossy webp":             riff(lossy),
		"lossy webp, one row":    riff(webpChunk("VP8 ", plainVP8(16000, 1))),
		"lossless webp":          riff(webpChunk("VP8L", solidVP8L(width, height, clear))),
		"packed webp":            riff(webpChunk("VP8L", packedVP8L(width, height, clear))),
		"webp alpha":             riff(canvas, webpChunk("ALPH", alpha), lossy),
		"webp packed alpha":      riff(canvas, webpChunk("ALPH", packedAlpha), lossy),
		"webp plain alpha":       riff(canvas, webpChunk("ALPH", plainAlpha), lossy),
		"animation, plain alpha": riff(vp8x(1<<1|1<<4, width, height), animationFrame(0, 0, width, height, append(webpChunk("ALPH", plainAlpha), lossy...))),
	} {
		t.Run(name, func(t *testing.T) {
			file := &reader{ctx: t.Context(), source: sourceOf(content)}
			header, err := readHeader(file)
			require.NoError(t, err)
			used := allocated(func() { _, err = header.decode(file) })
			require.NoError(t, err)
			t.Logf("estimate %d, used %d", header.memory, used)
			assert.LessOrEqual(t, used, uint64(header.memory)+200_000)
		})
	}
}

// The decoder allocates the first part of a lossy WebP before it notices that it is missing.
func TestEstimateOfMissingWebPData(t *testing.T) {
	data := bytes.Clone(plainVP8(16, 16)[:20])
	data[0], data[1], data[2] = 0xf0, 0xff, 0xff
	file := &reader{ctx: t.Context(), source: sourceOf(riff(webpChunk("VP8 ", data)))}
	header, err := readHeader(file)
	require.NoError(t, err)
	used := allocated(func() { _, err = header.decode(file) })
	require.Error(t, err)
	assert.LessOrEqual(t, used, uint64(header.memory)+200_000)
	assert.Greater(t, used, uint64(400_000))
}

// The time for a JPEG depends on how often its scans visit the blocks of the image.
func TestScansAreLimitedByTheirWork(t *testing.T) {
	repeated := func(scan jpegScan, count int) []jpegScan {
		scans := make([]jpegScan, count)
		for i := range scans {
			scans[i] = scan
		}
		return scans
	}
	refining := append([]jpegScan{dcScan(0, 0, 0), acScan(0, 1, 63, 0, 1)}, repeated(acScan(0, 1, 63, 1, 0), 100)...)
	for name, content := range map[string][]byte{
		"progressive": grayJPEG(markerSOF2, 1000, 1000, []byte{0x11}, repeated(acScan(0, 1, 63, 0, 0), 100)...),
		"refining":    grayJPEG(markerSOF2, 1000, 1000, []byte{0x11}, refining...),
		"sequential":  grayJPEG(markerSOF0, 1000, 1000, []byte{0x11}, repeated(sequentialScan(0), 10)...),
		"all colors":  grayJPEG(markerSOF0, 1000, 1000, []byte{0x22, 0x11, 0x11}, repeated(sequentialScan(0, 1, 2), 6)...),
	} {
		_, err := Make(t.Context(), sourceOf(content), Size{Width: 10}, testLimits)
		require.ErrorIs(t, err, errTooManyScans, name)
	}

	// What encoders write is accepted, up to the largest image of each kind.
	for name, content := range map[string][]byte{
		"gray":  progressiveFile(1000, 1000, 0x11),
		"4:2:0": progressiveFile(1000, 1000, 0x22, 0x11, 0x11),
		"4:2:2": progressiveFile(1000, 1000, 0x21, 0x11, 0x11),
		"4:4:4": progressiveFile(792, 792, 0x11, 0x11, 0x11),
		"cmyk":  progressiveFile(704, 704, 0x11, 0x11, 0x11, 0x11),
		"thin":  progressiveFile(1, 65535, 0x22, 0x11, 0x11),
		// A small image can have more scans, because they are cheap.
		"small": grayJPEG(markerSOF2, 100, 100, []byte{0x11}, repeated(acScan(0, 1, 63, 0, 0), 400)...),
	} {
		_, err := Make(t.Context(), sourceOf(content), Size{Width: 10}, testLimits)
		require.NoError(t, err, name)
	}
}

// Photos have small versions of themselves in their metadata, with scans that the decoder skips.
func TestScansInSegmentsAreNotCounted(t *testing.T) {
	content := encodeJPEG(t, halves(1000, 1000))
	segment := append([]byte{0xff, 0xfe, 0xff, 0xff}, bytes.Repeat([]byte{0xff, markerSOS, 0, 8, 1, 1, 0, 0, 63, 0, 0}, 65533/11+1)[:65533]...)
	content = bytes.Join([][]byte{content[:2], segment, content[2:]}, nil)
	makeThumbnail(t, content, Size{Width: 10})
}

func TestPanicOfADecoder(t *testing.T) {
	source := sourceOf(make([]byte, 100))
	source.Open = func(context.Context, int64, int64) (io.ReadCloser, error) { panic("a mistake") }
	_, err := Make(t.Context(), source, Size{Width: 10}, testLimits)
	require.ErrorIs(t, err, ErrSource)
}
