package thumbnail

import (
	"context"
	"image"
	"image/color"
	"image/color/palette"
	"testing"
	"time"
)

// No file may need more memory than the app reserves for it. The allowance is for the
// buffers of the decoders, and for what they allocate again and again.
func FuzzMemory(f *testing.F) {
	paletted := image.NewPaletted(image.Rect(0, 0, 60, 40), palette.Plan9)
	lossy, clear := webpChunk("VP8 ", plainVP8(48, 32)), color.NRGBA{1, 2, 3, 4}
	tables, _, _ := tablesVP8L(20)
	for _, content := range [][]byte{
		encodeJPEG(f, halves(60, 40)), encodePNG(f, halves(60, 40)), encodeGIF(f, image.Pt(60, 40), paletted, paletted),
		interlacedGIF(f, paletted), blackPNG(f, 40, 30, 16, 6),
		progressiveFile(64, 48, 0x22, 0x11, 0x11), progressiveFile(64, 48, 0x11, 0x11, 0x11, 0x11),
		rgbFile(markerSOF2, 64, 48, false, 0x22, 0x11, 0x11), rgbFile(markerSOF0, 64, 48, true, 0x21, 0x11, 0x11),
		riff(lossy), riff(webpChunk("VP8L", solidVP8L(60, 40, clear))), riff(webpChunk("VP8L", packedVP8L(60, 40, clear))),
		riff(webpChunk("VP8L", tables)),
		riff(vp8x(1<<4, 48, 32), webpChunk("ALPH", append([]byte{1}, solidVP8L(48, 32, clear)[5:]...)), lossy),
		riff(vp8x(1<<1|1<<4, 200, 120), animationFrame(8, 4, 48, 32, append(webpChunk("ALPH", make([]byte, 48*32+1)), lossy...))),
		frameWithSides(0, 4), frameWithSides(4, 0),
	} {
		f.Add(content)
	}

	f.Fuzz(func(t *testing.T, content []byte) {
		reserved := int64(0)
		limits := Limits{MaxPixels: 100_000, MaxBytes: 10 << 20, Timeout: 5 * time.Second}
		limits.Reserve = func(_ context.Context, bytes int64) (func(), error) {
			reserved = bytes
			return func() {}, nil
		}
		var err error
		used := allocated(func() { _, err = Make(t.Context(), sourceOf(content), Size{Width: 50}, limits) })
		if used > uint64(reserved)*2+3<<20 {
			t.Fatalf("reserved %d, allocated %d: %v", reserved, used, err)
		}
	})
}
