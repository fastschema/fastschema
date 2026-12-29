package thumbnail

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/color/palette"
	"image/draw"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/image/bmp"
)

func TestFormats(t *testing.T) {
	picture := halves(48, 32)
	paletted := image.NewPaletted(picture.Rect, color.Palette{red, blue})
	draw.Draw(paletted, paletted.Rect, picture, image.Point{}, draw.Src)
	deep := image.NewNRGBA64(picture.Rect)
	draw.Draw(deep, deep.Rect, picture, image.Point{}, draw.Src)
	bitmap := new(bytes.Buffer)
	require.NoError(t, bmp.Encode(bitmap, picture))
	lossy := fromBase64(t, lossyWebP)

	for name, content := range map[string][]byte{
		"jpeg":             encodeJPEG(t, picture),
		"progressive jpeg": fromBase64(t, progressiveJPEG),
		"png":              encodePNG(t, picture),
		"png palette":      encodePNG(t, paletted),
		"png 16 bit":       encodePNG(t, deep),
		"gif":              encodeGIF(t, image.Pt(48, 32), paletted, image.NewPaletted(picture.Rect, palette.Plan9)),
		"bmp":              bitmap.Bytes(),
		"webp":             lossy,
		"animated webp": riff(vp8x(1<<1, 48, 32), webpChunk("ANIM", make([]byte, 6)),
			animationFrame(0, 0, 48, 32, lossy[12:]), animationFrame(0, 0, 48, 32, webpChunk("VP8L", solidVP8L(48, 32, red)))),
	} {
		t.Run(name, func(t *testing.T) {
			result, thumbnail := makeThumbnail(t, content, Size{Width: 24, Height: 24})
			assert.Equal(t, image.Pt(24, 16), result.Bounds().Size())
			assert.Equal(t, "image/jpeg", thumbnail.Type)
			// So small a JPEG has its own differences, so the picture is compared before that.
			picture := makePicture(t, content, Size{Width: 24, Height: 24})
			for x, want := range map[int]color.NRGBA{4: red, 20: blue} {
				requireColor(t, want, picture, x, 8)
				requireColorWithin(t, 8, want, result, x, 8)
			}
		})
	}
}

// The colors of a lossy WebP have a smaller range than those of a JPEG.
func TestRangeOfLossyWebP(t *testing.T) {
	image64 := fromBase64(t, whiteAndBlackWebP)[12:]
	alpha := webpChunk("ALPH", append([]byte{0}, bytes.Repeat([]byte{128}, 64*32)...))
	for name, tt := range map[string]struct {
		content []byte
		alpha   uint8
	}{
		"image":     {riff(image64), 255},
		"alpha":     {riff(vp8x(1<<4, 64, 32), alpha, image64), 128},
		"animation": {riff(vp8x(1<<1, 64, 32), animationFrame(0, 0, 64, 32, image64)), 255},
		"animation with alpha": {
			riff(vp8x(1<<1|1<<4, 64, 32), animationFrame(0, 0, 64, 32, append(bytes.Clone(alpha), image64...))), 128,
		},
	} {
		t.Run(name, func(t *testing.T) {
			result, _ := makeThumbnail(t, tt.content, Size{Width: 16})
			requireColor(t, color.NRGBA{255, 255, 255, tt.alpha}, result, 2, 4)
			requireColor(t, color.NRGBA{0, 0, 0, tt.alpha}, result, 13, 4)
		})
	}
}

func TestLosslessWebP(t *testing.T) {
	result, _ := makeThumbnail(t, riff(webpChunk("VP8L", solidVP8L(300, 200, blue))), Size{Width: 30})
	assert.Equal(t, image.Pt(30, 20), result.Bounds().Size())
	requireColor(t, blue, result, 15, 10)
}

func TestTransparency(t *testing.T) {
	faded := halves(48, 32)
	for i := 3; i < len(faded.Pix); i += 4 {
		faded.Pix[i] = 100
	}
	lossy := fromBase64(t, lossyWebPAlpha)
	for name, content := range map[string][]byte{
		"png":  encodePNG(t, faded),
		"webp": lossy,
		"animated webp": riff(vp8x(1<<1|1<<4, 48, 32), webpChunk("ANIM", make([]byte, 6)),
			animationFrame(0, 0, 48, 32, lossy[12+18:])),
	} {
		t.Run(name, func(t *testing.T) {
			result, thumbnail := makeThumbnail(t, content, Size{Width: 24, Height: 24})
			assert.Equal(t, "image/png", thumbnail.Type)
			_, _, _, alpha := result.At(12, 8).RGBA()
			assert.InDelta(t, 0x7000, alpha, 0x2800)
		})
	}

	// The color of pixels that cannot be seen must not leak into their neighbors.
	picture := halves(40, 40)
	draw.Draw(picture, image.Rect(0, 0, 20, 40), image.NewUniform(color.NRGBA{255, 0, 0, 0}), image.Point{}, draw.Src)
	result, _ := makeThumbnail(t, encodePNG(t, picture), Size{Width: 1})
	requireColor(t, color.NRGBA{20, 60, 220, 128}, result, 0, 0)
}

// The first frame of an animation can be smaller than the canvas.
func TestSmallFirstFrame(t *testing.T) {
	frame := image.NewPaletted(image.Rect(20, 10, 40, 30), color.Palette{blue})
	lossless := webpChunk("VP8L", solidVP8L(20, 20, blue))
	for name, content := range map[string][]byte{
		"gif": encodeGIF(t, image.Pt(40, 40), frame),
		"webp": riff(vp8x(1<<1, 40, 40), webpChunk("ANIM", make([]byte, 6)),
			animationFrame(20, 10, 20, 20, lossless)),
	} {
		result, _ := makeThumbnail(t, content, Size{Width: 20})
		assert.Equal(t, image.Pt(20, 20), result.Bounds().Size(), name)
		requireColor(t, color.NRGBA{}, result, 5, 10)
		requireColor(t, blue, result, 15, 10)
		requireColor(t, color.NRGBA{}, result, 15, 2)
	}
}

func TestSizes(t *testing.T) {
	for _, tt := range []struct {
		width, height int
		size          Size
		want          image.Point
	}{
		{400, 200, Size{Width: 100, Height: 100}, image.Pt(100, 50)},
		{200, 400, Size{Width: 100, Height: 100}, image.Pt(50, 100)},
		{400, 200, Size{Width: 100}, image.Pt(100, 50)},
		{400, 200, Size{Height: 100}, image.Pt(200, 100)},
		{50, 20, Size{Width: 100, Height: 100}, image.Pt(50, 20)},
		{1000, 2, Size{Width: 100, Height: 100}, image.Pt(100, 1)},
		{1, 1, Size{Width: 100}, image.Pt(1, 1)},
		{400, 200, Size{Width: 100, Height: 100, Cover: true}, image.Pt(100, 100)},
		{400, 200, Size{Width: 300, Height: 50, Cover: true}, image.Pt(300, 50)},
		{50, 20, Size{Width: 100, Height: 100, Cover: true}, image.Pt(50, 20)},
		{400, 50, Size{Width: 100, Height: 100, Cover: true}, image.Pt(100, 50)},
		{101, 67, Size{Width: 33, Height: 33, Cover: true}, image.Pt(33, 33)},
	} {
		result, _ := makeThumbnail(t, encodePNG(t, halves(tt.width, tt.height)), tt.size)
		assert.Equal(t, tt.want, result.Bounds().Size(), "%v", tt)
	}
}

func TestCoverUsesTheCenter(t *testing.T) {
	picture := halves(300, 100)
	draw.Draw(picture, image.Rect(0, 0, 100, 100), image.White, image.Point{}, draw.Src)
	result, _ := makeThumbnail(t, encodePNG(t, picture), Size{Width: 50, Height: 50, Cover: true})
	requireColor(t, red, result, 1, 25)
	requireColor(t, blue, result, 48, 25)
}

func TestResizeAverages(t *testing.T) {
	picture := image.NewNRGBA(image.Rect(0, 0, 3, 3))
	for i := range 9 {
		picture.SetNRGBA(i%3, i/3, color.NRGBA{uint8(i * 10), 0, 0, 255})
	}
	// Each new pixel has 1.5 x 1.5 pixels: a whole one, two halves and a quarter.
	result := resize(picture, picture.Rect, Size{Width: 2})
	assert.Equal(t, []uint8{13, 0, 0, 255, 27, 0, 0, 255, 53, 0, 0, 255, 67, 0, 0, 255}, result.Pix)
}

func TestOrientation(t *testing.T) {
	// The left half of the stored picture is red. This is where it is after turning.
	for value, isRed := range map[uint16]func(x, y int) bool{
		0: func(x, _ int) bool { return x < 20 },
		1: func(x, _ int) bool { return x < 20 },
		2: func(x, _ int) bool { return x >= 20 },
		3: func(x, _ int) bool { return x >= 20 },
		4: func(x, _ int) bool { return x < 20 },
		5: func(_, y int) bool { return y < 20 },
		6: func(_, y int) bool { return y < 20 },
		7: func(_, y int) bool { return y >= 20 },
		8: func(_, y int) bool { return y >= 20 },
		9: func(x, _ int) bool { return x < 20 },
	} {
		want := image.Pt(40, 20)
		if value >= 5 && value <= 8 {
			want = image.Pt(20, 40)
		}
		picture := halves(80, 40)
		little, big := exif(binary.LittleEndian, value), exif(binary.BigEndian, value)
		plain := encodePNG(t, picture)
		lossless := webpChunk("VP8L", solidVP8L(80, 40, red))
		for name, content := range map[string][]byte{
			"jpeg": withEXIF(encodeJPEG(t, picture), little),
			"big":  withEXIF(encodeJPEG(t, picture), big),
			"png":  bytes.Join([][]byte{plain[:33], pngChunk("eXIf", big), plain[33:]}, nil),
			"webp": riff(vp8x(1<<3, 80, 40), lossless, webpChunk("EXIF", append([]byte("Exif\x00\x00"), little...))),
		} {
			// The size is for the upright image.
			result, thumbnail := makeThumbnail(t, content, Size{Width: want.X, Height: 100})
			assert.Equal(t, want, result.Bounds().Size(), "%s %d", name, value)
			assert.NotContains(t, string(thumbnail.Content), "Secret Camera")
			assert.NotContains(t, string(thumbnail.Content), "Exif")
			if name == "webp" {
				continue
			}
			for _, at := range []image.Point{{4, 4}, {want.X - 5, 4}, {4, want.Y - 5}, {want.X - 5, want.Y - 5}} {
				expected := blue
				if isRed(at.X, at.Y) {
					expected = red
				}
				requireColor(t, expected, result, at.X, at.Y)
			}
		}
	}
}

// The corners tell apart the orientations that TestOrientation cannot.
func TestOrientationCorners(t *testing.T) {
	picture := image.NewRGBA(image.Rect(0, 0, 3, 2))
	picture.SetRGBA(0, 0, color.RGBA{R: 1, A: 255})
	picture.SetRGBA(2, 0, color.RGBA{R: 2, A: 255})
	for value, corners := range map[orientation][2]image.Point{
		1: {{0, 0}, {2, 0}}, 2: {{2, 0}, {0, 0}}, 3: {{2, 1}, {0, 1}}, 4: {{0, 1}, {2, 1}},
		5: {{0, 0}, {0, 2}}, 6: {{1, 0}, {1, 2}}, 7: {{1, 2}, {1, 0}}, 8: {{0, 2}, {0, 0}},
	} {
		turned := value.apply(picture)
		assert.Equal(t, uint8(1), turned.RGBAAt(corners[0].X, corners[0].Y).R, value)
		assert.Equal(t, uint8(2), turned.RGBAAt(corners[1].X, corners[1].Y).R, value)
	}
}

func TestInvalidEXIF(t *testing.T) {
	valid := exif(binary.LittleEndian, 6)
	require.Equal(t, orientation(6), tiffOrientation(valid))
	for i := range 8 + 2 + 2*12 {
		assert.Zero(t, tiffOrientation(valid[:i]), i)
	}
	for _, offset := range []uint32{0xffffffff, uint32(len(valid)), uint32(len(valid)) - 1} {
		changed := bytes.Clone(valid)
		binary.LittleEndian.PutUint32(changed[4:], offset)
		assert.Zero(t, tiffOrientation(changed))
	}
	assert.Zero(t, exifOrientation(append([]byte("http://ns.adobe.com/xap/1.0/\x00"), valid...)))
}
