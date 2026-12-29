package thumbnail

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/color/palette"
	"io"
	"math"
	"runtime"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// allocated returns how many bytes a function allocates. This is never less than the memory
// that it uses at the same time.
func allocated(function func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	function()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func gifScreen(width, height uint16) []byte {
	data := binary.LittleEndian.AppendUint16([]byte("GIF89a"), width)
	return append(binary.LittleEndian.AppendUint16(data, height), 0, 0, 0)
}

func lying(file []byte, offset int, size uint32) []byte {
	file = bytes.Clone(file)
	binary.LittleEndian.PutUint32(file[offset:], size)
	return file
}

// These files must be refused by their header, so they must not need memory.
func TestRefusedHeaders(t *testing.T) {
	bitmap := append([]byte("BM"), make([]byte, 52)...)
	for offset, value := range map[int]uint32{10: 54, 14: 40, 18: 30000, 22: 30000, 26: 24<<16 | 1} {
		binary.LittleEndian.PutUint32(bitmap[offset:], value)
	}
	large := webpChunk("VP8L", solidVP8L(16384, 16384, red))
	lossy := fromBase64(t, lossyWebP)
	wide := bytes.Clone(lossy)
	binary.LittleEndian.PutUint16(wide[26:], 16383)
	binary.LittleEndian.PutUint16(wide[28:], 16383)

	for name, content := range map[string][]byte{
		"empty":                {},
		"one byte":             {0xff},
		"text":                 []byte("This is not an image at all."),
		"page":                 []byte("<html><script>alert(1)</script></html>"),
		"svg":                  []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"/>`),
		"pdf":                  []byte("%PDF-1.7 and more text"),
		"tiff":                 append([]byte("II*\x00\x08\x00\x00\x00"), make([]byte, 100)...),
		"jpeg":                 frameHeader(0xc0, 65535, 65535, 0x11),
		"jpeg without height":  frameHeader(0xc0, 100, 0, 0x11),
		"jpeg components":      frameHeader(0xc0, 100, 100, 0x11, 0x11, 0x11, 0x11, 0x11),
		"jpeg sampling":        frameHeader(0xc0, 100, 100, 0x00),
		"jpeg lossless":        frameHeader(0xc3, 100, 100, 0x11),
		"jpeg without frame":   {0xff, 0xd8, 0xff, 0xd9, 0, 0, 0, 0, 0, 0, 0, 0},
		"progressive jpeg":     frameHeader(0xc2, 900, 900, 0x11, 0x11, 0x11),
		"progressive cmyk":     frameHeader(0xc2, 800, 800, 0x11, 0x11, 0x11, 0x11),
		"png":                  pngStart(1_000_001, 1, 8, 6, 0),
		"png with large sides": pngStart(0x7fffffff, 0x7fffffff, 16, 6, 1),
		"png with zero":        pngStart(0, 10, 8, 6, 0),
		"png wide":             pngStart(70_000, 1, 8, 6, 0),
		"interlaced 16 bit":    append(pngStart(900, 900, 16, 6, 1), pngChunk("IDAT", nil)...),
		"gif":                  append(gifScreen(65535, 65535), 0x2c),
		"bmp":                  bitmap,
		"webp":                 riff(large),
		"webp lossy":           wide,
		"webp small canvas":    riff(vp8x(0, 10, 10), large),
		"webp animation":       riff(vp8x(1<<1, 10, 10), animationFrame(0, 0, 10, 10, large)),
		"webp outside":         riff(vp8x(1<<1, 10, 10), animationFrame(8, 0, 10, 10, webpChunk("VP8L", solidVP8L(10, 10, red)))),
		"webp file size":       lying(lossy, 4, 0xfffffff0),
		"webp chunk size":      lying(lossy, 16, 0x7ffffff0),
		"webp both sizes":      lying(lying(lossy, 4, 0x7ffffff8), 16, 0x7fffffe0),
		"webp without image":   riff(webpChunk("ABCD", nil), webpChunk("ABCD", nil)),
		"webp many chunks":     riff(bytes.Repeat(webpChunk("ABCD", nil), 1000), webpChunk("VP8L", solidVP8L(10, 10, red))),
	} {
		t.Run(name, func(t *testing.T) {
			var err error
			used := allocated(func() {
				_, err = Make(t.Context(), sourceOf(content), Size{Width: 10}, testLimits)
			})
			require.ErrorIs(t, err, ErrSource)
			assert.Less(t, used, uint64(1<<20))
		})
	}

	small := testLimits
	small.MaxBytes = 10
	_, err := Make(t.Context(), sourceOf(encodePNG(t, halves(10, 10))), Size{Width: 10}, small)
	require.ErrorIs(t, err, ErrSource)
}

// The canvas of an animation is what the memory for the thumbnail depends on, not the
// memory for the source.
func TestLargeAnimationCanvas(t *testing.T) {
	content := riff(vp8x(1<<1, 1000, 1000), animationFrame(0, 0, 10, 10, webpChunk("VP8L", solidVP8L(10, 10, red))))
	result, _ := makeThumbnail(t, content, Size{Width: 100})
	assert.Equal(t, image.Pt(100, 100), result.Bounds().Size())
}

// These files have an allowed header, but not the pixels that it announces.
func TestMemoryOfFilesThatEndEarly(t *testing.T) {
	const pixels = 900 * 1000
	scan := []byte{0xff, 0xda, 0, 12, 3, 1, 0, 2, 0, 3, 0, 0, 63, 0}
	paletted := encodeGIF(t, image.Pt(900, 1000), image.NewPaletted(image.Rect(0, 0, 900, 1000), palette.Plan9))
	for name, content := range map[string][]byte{
		"jpeg":        append(frameHeader(0xc0, 900, 1000, 0x11, 0x11, 0x11), scan...),
		"png":         append(pngStart(900, 1000, 16, 6, 0), pngChunk("IDAT", []byte{0x78, 0x9c, 0, 0})...),
		"interlaced":  append(pngStart(900, 1000, 8, 6, 1), pngChunk("IDAT", []byte{0x78, 0x9c, 0, 0})...),
		"gif":         paletted[:len(paletted)/2],
		"webp lossy":  fromBase64(t, lossyWebP)[:60],
		"webp losses": riff(webpChunk("VP8L", solidVP8L(900, 1000, red)[:7])),
	} {
		t.Run(name, func(t *testing.T) {
			var err error
			used := allocated(func() {
				_, err = Make(t.Context(), sourceOf(content), Size{Width: 10}, testLimits)
			})
			require.ErrorIs(t, err, ErrSource)
			assert.Less(t, used, uint64(pixels*BytesPerPixel+1<<20))
		})
	}
}

// The estimate from the header must not be less than what the decoder really uses.
func TestMemoryIsWithinTheEstimate(t *testing.T) {
	picture := halves(1000, 800)
	faded := halves(1000, 800)
	faded.Pix[3] = 100
	paletted := image.NewPaletted(picture.Rect, palette.Plan9)
	for name, content := range map[string][]byte{
		"jpeg":  encodeJPEG(t, picture),
		"gray":  encodeJPEG(t, image.NewGray(picture.Rect)),
		"png":   encodePNG(t, faded),
		"deep":  encodePNG(t, image.NewNRGBA64(picture.Rect)),
		"gif":   encodeGIF(t, image.Pt(1000, 800), paletted),
		"webp":  riff(webpChunk("VP8L", solidVP8L(1000, 800, color.NRGBA{1, 2, 3, 4}))),
		"small": fromBase64(t, progressiveJPEG),
	} {
		file := &reader{ctx: t.Context(), source: sourceOf(content)}
		header, err := readHeader(file)
		require.NoError(t, err, name)
		used := allocated(func() {
			_, err = header.decode(file)
		})
		require.NoError(t, err, name)
		assert.LessOrEqual(t, used, uint64(header.memory)+300_000, name)
	}
}

func TestScanBomb(t *testing.T) {
	file := fromBase64(t, progressiveJPEG)
	start := bytes.LastIndex(file, []byte{0xff, 0xda})
	scan := file[start : len(file)-2]
	bomb := append(bytes.Clone(file[:start]), bytes.Repeat(scan, 600)...)
	_, err := Make(t.Context(), sourceOf(append(bomb, 0xff, 0xd9)), Size{Width: 10}, testLimits)
	require.ErrorIs(t, err, ErrSource)
	require.ErrorIs(t, err, errTooManyScans)
}

func TestScanLimiterCountsAcrossReads(t *testing.T) {
	scan := []byte{0xff, markerSOS, 0, 8, 1, 7, 0, 0, 63, 0, 1, 2, 0xff, 0, markerSOS, 0xff, markerRST0, 3}
	limiter := func(content io.Reader, left int64) *scanLimiter {
		layout := &frame{components: []byte{7}, blocks: []int64{10}}
		return &scanLimiter{reader: content, check: func() error { return nil }, frame: layout, left: left}
	}
	data := append([]byte{0xff, markerSOI}, bytes.Repeat(scan, maxScans)...)
	for _, oneByte := range []bool{false, true} {
		open := func(data []byte, left int64) io.Reader {
			if oneByte {
				return iotest.OneByteReader(limiter(iotest.OneByteReader(bytes.NewReader(data)), left))
			}
			return limiter(bytes.NewReader(data), left)
		}
		read, err := io.ReadAll(open(data, math.MaxInt64))
		require.NoError(t, err)
		assert.Equal(t, data, read)
		_, err = io.ReadAll(open(append(bytes.Clone(data), scan...), math.MaxInt64))
		require.ErrorIs(t, err, errTooManyScans)

		// Each scan visits 10 blocks.
		_, err = io.ReadAll(open(data, 10*maxScans))
		require.NoError(t, err)
		_, err = io.ReadAll(open(data, 10*maxScans-1))
		require.ErrorIs(t, err, errTooManyScans)
	}
}

// Many scans fit into one read of the decoder, which must not go on when the time is over.
func TestTimeIsCheckedForEachScan(t *testing.T) {
	content := grayJPEG(markerSOF2, 80, 80, []byte{0x11}, usualScans(1)...)
	checks, over := 0, errors.New("the time is over")
	limiter := &scanLimiter{reader: bytes.NewReader(content), frame: &frame{}, left: math.MaxInt64}
	limiter.check = func() error {
		if checks++; checks > 3 {
			return over
		}
		return nil
	}
	read, err := io.ReadAll(limiter)
	require.ErrorIs(t, err, over)
	assert.Equal(t, 3, bytes.Count(read, []byte{0xff, markerSOS}))
	assert.Less(t, len(content), 4096)
}

// A file that ends at any place, or with a changed byte, must not end the app.
func TestDamagedFiles(t *testing.T) {
	paletted := image.NewPaletted(image.Rect(0, 0, 20, 20), color.Palette{red, blue})
	for name, content := range map[string][]byte{
		"jpeg":        withEXIF(encodeJPEG(t, halves(20, 20)), exif(binary.BigEndian, 6)),
		"progressive": fromBase64(t, progressiveJPEG),
		"png":         encodePNG(t, halves(20, 20)),
		"gif":         encodeGIF(t, image.Pt(20, 20), paletted, paletted),
		"webp":        fromBase64(t, lossyWebPAlpha),
		"lossless":    riff(webpChunk("VP8L", solidVP8L(20, 20, red))),
		"animation":   riff(vp8x(1<<1|1<<4, 48, 32), animationFrame(0, 0, 48, 32, fromBase64(t, lossyWebPAlpha)[30:])),
	} {
		for i := range content {
			for _, changed := range [][]byte{content[:i], withByte(content, i, 0xff), withByte(content, i, content[i]^0x41), withByte(content, i, 0)} {
				thumbnail, err := Make(t.Context(), sourceOf(changed), Size{Width: 8}, testLimits)
				if err != nil {
					require.ErrorIs(t, err, ErrSource, "%s %d", name, i)
					continue
				}
				require.NotEmpty(t, thumbnail.Content)
			}
		}
	}
}

func withByte(content []byte, index int, value byte) []byte {
	content = bytes.Clone(content)
	content[index] = value
	return content
}

func TestStoreErrors(t *testing.T) {
	content := encodePNG(t, halves(200, 200))
	broken := errors.New("the store is not reachable")
	source := sourceOf(content)
	source.Open = func(context.Context, int64, int64) (io.ReadCloser, error) { return nil, broken }
	_, err := Make(t.Context(), source, Size{Width: 10}, testLimits)
	require.ErrorIs(t, err, broken)
	require.NotErrorIs(t, err, ErrSource)

	source.Open = func(_ context.Context, _, _ int64) (io.ReadCloser, error) {
		return io.NopCloser(io.MultiReader(bytes.NewReader(content[:100]), iotest.ErrReader(broken))), nil
	}
	_, err = Make(t.Context(), source, Size{Width: 10}, testLimits)
	require.ErrorIs(t, err, broken)
	require.NotErrorIs(t, err, ErrSource)
}

type slowReader struct{ reader io.Reader }

func (s slowReader) Read(data []byte) (int, error) {
	time.Sleep(time.Millisecond)
	return s.reader.Read(data[:1])
}

func TestTimeout(t *testing.T) {
	content := encodeJPEG(t, halves(500, 500))
	source := sourceOf(content)
	source.Open = func(context.Context, int64, int64) (io.ReadCloser, error) {
		return io.NopCloser(slowReader{bytes.NewReader(content)}), nil
	}
	limits := testLimits
	limits.Timeout = 50 * time.Millisecond
	start := time.Now()
	_, err := Make(t.Context(), source, Size{Width: 10}, limits)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func FuzzMake(f *testing.F) {
	f.Add(encodeJPEG(f, halves(20, 20)))
	f.Add(encodePNG(f, halves(20, 20)))
	f.Add(encodeGIF(f, image.Pt(20, 20), image.NewPaletted(image.Rect(0, 0, 20, 20), palette.Plan9)))
	for _, file := range []string{lossyWebP, lossyWebPAlpha, progressiveJPEG} {
		f.Add(fromBase64(f, file))
	}
	f.Add(riff(vp8x(1<<1|1<<4, 48, 32), animationFrame(0, 0, 48, 32, fromBase64(f, lossyWebPAlpha)[30:])))
	limits := testLimits
	limits.MaxPixels = 100_000
	f.Fuzz(func(t *testing.T, content []byte) {
		if _, err := Make(t.Context(), sourceOf(content), Size{Width: 8, Height: 8, Cover: true}, limits); err != nil {
			require.ErrorIs(t, err, ErrSource)
		}
	})
}
