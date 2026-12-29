package thumbnail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

var testLimits = Limits{MaxPixels: 1_000_000, MaxBytes: 10 << 20, Timeout: 10 * time.Second}

var (
	red  = color.NRGBA{200, 30, 40, 255}
	blue = color.NRGBA{20, 60, 220, 255}
)

func sourceOf(content []byte) Source {
	return Source{Size: int64(len(content)), Open: func(_ context.Context, offset, length int64) (io.ReadCloser, error) {
		return io.NopCloser(io.NewSectionReader(bytes.NewReader(content), offset, length)), nil
	}}
}

func makeThumbnail(t *testing.T, content []byte, size Size) (image.Image, *Thumbnail) {
	t.Helper()
	thumbnail, err := Make(t.Context(), sourceOf(content), size, testLimits)
	require.NoError(t, err)
	picture, format, err := image.Decode(bytes.NewReader(thumbnail.Content))
	require.NoError(t, err)
	require.Equal(t, thumbnail.Type, "image/"+format)
	return picture, thumbnail
}

// halves returns a picture whose left half is red and whose right half is blue.
func halves(width, height int) *image.NRGBA {
	picture := image.NewNRGBA(image.Rect(0, 0, width, height))
	draw.Draw(picture, picture.Rect, image.NewUniform(blue), image.Point{}, draw.Src)
	draw.Draw(picture, image.Rect(0, 0, width/2, height), image.NewUniform(red), image.Point{}, draw.Src)
	return picture
}

// requireColor allows the differences of a lossy format, but not those of a wrong color model.
func requireColor(t *testing.T, want color.NRGBA, picture image.Image, x, y int) {
	t.Helper()
	requireColorWithin(t, 4, want, picture, x, y)
}

func requireColorWithin(t *testing.T, delta float64, want color.NRGBA, picture image.Image, x, y int) {
	t.Helper()
	got := color.NRGBAModel.Convert(picture.At(x, y)).(color.NRGBA)
	for _, pair := range [][2]uint8{{want.R, got.R}, {want.G, got.G}, {want.B, got.B}, {want.A, got.A}} {
		require.InDelta(t, pair[0], pair[1], delta, "%v at %d,%d instead of %v", got, x, y, want)
	}
}

// makePicture returns a thumbnail before it is encoded.
func makePicture(t *testing.T, content []byte, size Size) image.Image {
	t.Helper()
	file := &reader{ctx: t.Context(), source: sourceOf(content)}
	header, err := readHeader(file)
	require.NoError(t, err)
	decoded, err := header.decode(file)
	require.NoError(t, err)
	return resize(decoded, header.canvas(), size)
}

func encodeJPEG(t testing.TB, picture image.Image) []byte {
	t.Helper()
	file := new(bytes.Buffer)
	require.NoError(t, jpeg.Encode(file, picture, &jpeg.Options{Quality: 95}))
	return file.Bytes()
}

func encodePNG(t testing.TB, picture image.Image) []byte {
	t.Helper()
	file := new(bytes.Buffer)
	require.NoError(t, png.Encode(file, picture))
	return file.Bytes()
}

func encodeGIF(t testing.TB, screen image.Point, frames ...*image.Paletted) []byte {
	t.Helper()
	file := new(bytes.Buffer)
	require.NoError(t, gif.EncodeAll(file, &gif.GIF{
		Image: frames, Delay: make([]int, len(frames)), Config: image.Config{Width: screen.X, Height: screen.Y},
	}))
	return file.Bytes()
}

func fromBase64(t testing.TB, text string) []byte {
	t.Helper()
	content, err := base64.StdEncoding.DecodeString(text)
	require.NoError(t, err)
	return content
}

// whiteAndBlackWebP has 64 x 32 pixels. The left half is white.
const whiteAndBlackWebP = "UklGRjgAAABXRUJQVlA4ICwAAAAQAwCdASpAACAAPjEWiUMiISEWBAAgAwS0gAAuDNEJZoAA/v5V93+5Z4AAAA=="

// These files show halves(48, 32). In the second one, the transparency grows from the
// bottom to the top.
const (
	lossyWebP       = "UklGRloAAABXRUJQVlA4IE4AAACQAwCdASowACAAPrVOoUunJCMhsBVYAOAWiUAZRbgAApnpjbjAAP7r3i9cXNkYa//ln/UX1F8D4bpc6/yt8+pU//Ysf/RCsubmoHMAAAA="
	lossyWebPAlpha  = "UklGRpQAAABXRUJQVlA4WAoAAAAQAAAALwAAHwAAQUxQSCAAAAABuYzofxgUt23jpJf9t/Y7yR0iJmAC7EdPcA2ujE8JDlZQOCBOAAAAkAMAnQEqMAAgAD61TqFLpyQjIbAVWADgFolAGUW4AAKZ6Y24wAD+694vXFzZGGv/5Z/1F9RfA+G6XOv8rfPqVP/2LH/0QrLm5qBzAAAA"
	progressiveJPEG = "/9j/4AAQSkZJRgABAQAAAQABAAD/2wBDAA0JCgsKCA0LCgsODg0PEyAVExISEyccHhcgLikxMC4pLSwzOko+MzZGNywtQFdBRkxOUlNSMj5aYVpQYEpRUk//2wBDAQ4ODhMREyYVFSZPNS01T09PT09PT09PT09PT09PT09PT09PT09PT09PT09PT09PT09PT09PT09PT09PT09PT09PT0//wgARCAAgADADASIAAhEBAxEB/8QAFgABAQEAAAAAAAAAAAAAAAAAAAME/8QAFgEBAQEAAAAAAAAAAAAAAAAABQYD/9oADAMBAAIQAxAAAAHCMGEqyQOBA6on6JKskDgQO//EABQQAQAAAAAAAAAAAAAAAAAAAED/2gAIAQEAAQUCR//EABcRAAMBAAAAAAAAAAAAAAAAAAQQQgD/2gAIAQMBAT8Bx8s+V//EABcRAAMBAAAAAAAAAAAAAAAAAAQQQgD/2gAIAQIBAT8BwNMGl//EABQQAQAAAAAAAAAAAAAAAAAAAED/2gAIAQEABj8CR//EABQQAQAAAAAAAAAAAAAAAAAAAED/2gAIAQEAAT8hR//aAAwDAQACAAMAAAAQABBABB//xAAWEQEBAQAAAAAAAAAAAAAAAADBEAD/2gAIAQMBAT8QyFQn/8QAFhEBAQEAAAAAAAAAAAAAAAAAwRAA/9oACAECAQE/EMTSZ//EABQQAQAAAAAAAAAAAAAAAAAAAED/2gAIAQEAAT8QR//Z"
)

func riff(chunks ...[]byte) []byte {
	body := append([]byte("WEBP"), bytes.Join(chunks, nil)...)
	return append(binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(body))), body...)
}

func webpChunk(kind string, data []byte) []byte {
	result := append(binary.LittleEndian.AppendUint32([]byte(kind), uint32(len(data))), data...)
	if len(data)%2 != 0 {
		result = append(result, 0)
	}
	return result
}

func put24(value int) []byte {
	return []byte{byte(value), byte(value >> 8), byte(value >> 16)}
}

func vp8x(flags byte, width, height int) []byte {
	return webpChunk("VP8X", bytes.Join([][]byte{{flags, 0, 0, 0}, put24(width - 1), put24(height - 1)}, nil))
}

func animationFrame(x, y, width, height int, chunks []byte) []byte {
	return webpChunk("ANMF", bytes.Join([][]byte{
		put24(x / 2), put24(y / 2), put24(width - 1), put24(height - 1), {100, 0, 0, 0}, chunks,
	}, nil))
}

// solidVP8L returns the data of a lossless WebP with one color. It has the same few bytes
// for every size.
func solidVP8L(width, height int, c color.NRGBA) []byte {
	var bits, count uint64
	data := []byte{0x2f}
	write := func(value uint64, n uint64) {
		bits |= value << count
		for count += n; count >= 8; count -= 8 {
			data = append(data, byte(bits))
			bits >>= 8
		}
	}
	write(uint64(width-1), 14)
	write(uint64(height-1), 14)
	write(0, 1+3) // no hint for the transparency, the version
	write(0, 1+1+1)
	for _, symbol := range []uint8{c.G, c.R, c.B, c.A, 0} {
		write(1, 1) // a simple code
		write(0, 1) // with one symbol
		write(1, 1) // of 8 bits
		write(uint64(symbol), 8)
	}
	write(0, 7)
	return append(data, 0, 0, 0)
}

func pngChunk(kind string, data []byte) []byte {
	result := append(binary.BigEndian.AppendUint32(nil, uint32(len(data))), kind...)
	result = append(result, data...)
	return binary.BigEndian.AppendUint32(result, crc32.ChecksumIEEE(result[4:]))
}

func pngStart(width, height uint32, depth, colorType, interlace byte) []byte {
	data := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, width), height)
	return append([]byte("\x89PNG\r\n\x1a\n"), pngChunk("IHDR", append(data, depth, colorType, 0, 0, interlace))...)
}

// frameHeader returns the start of a JPEG with a frame header.
func frameHeader(marker byte, width, height int, samplings ...byte) []byte {
	data := []byte{0xff, 0xd8, 0xff, marker, 0, byte(8 + 3*len(samplings)), 8, byte(height >> 8), byte(height), byte(width >> 8), byte(width), byte(len(samplings))}
	for i, sampling := range samplings {
		data = append(data, byte(i+1), sampling, 0)
	}
	return data
}

func exif(order binary.AppendByteOrder, value uint16) []byte {
	data := []byte("II*\x00")
	if order == binary.AppendByteOrder(binary.BigEndian) {
		data = []byte("MM\x00*")
	}
	data = order.AppendUint32(data, 8)
	data = order.AppendUint16(data, 2)
	for _, entry := range [][2]uint16{{0x010f, 7}, {orientationTag, value}} {
		data = order.AppendUint16(order.AppendUint16(data, entry[0]), typeShort)
		data = order.AppendUint32(data, 1)
		data = append(order.AppendUint16(data, entry[1]), 0, 0)
	}
	return append(data, "Secret Camera"...)
}

func withEXIF(file []byte, data []byte) []byte {
	segment := append([]byte("Exif\x00\x00"), data...)
	start := binary.BigEndian.AppendUint16([]byte{0xff, 0xd8, 0xff, 0xe1}, uint16(len(segment)+2))
	return bytes.Join([][]byte{start, segment, file[2:]}, nil)
}
