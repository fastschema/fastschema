package thumbnail

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A small lossless WebP can have thousands of code tables.
func TestEstimateOfWebPTables(t *testing.T) {
	for _, groups := range []int{20, 2600} {
		data, _, _ := tablesVP8L(groups)
		content := riff(webpChunk("VP8L", data))
		file := &reader{ctx: t.Context(), source: sourceOf(content)}
		header, err := readHeader(file)
		require.NoError(t, err)
		used := allocated(func() { _, err = header.decode(file) })
		require.NoError(t, err)
		t.Logf("%d groups, %d bytes, estimate %d, used %d", groups, len(content), header.needed(), used)
		// The decoder also allocates a list for each table, which it needs only for a moment.
		assert.LessOrEqual(t, used, uint64(header.needed())*3/2+300_000)
		assert.LessOrEqual(t, header.needed(), testLimits.MaxMemory())
	}
}

// growthOfBuffer returns how much more than its size a buffer allocates when it grows, for a
// file of this size. With the race detector, the compiler makes a second slice each time.
func growthOfBuffer(size int) uint64 {
	const step = 1 << 20
	if allocated(func() { new(bytes.Buffer).Grow(step) }) < step*3/2 {
		return 0
	}

	return uint64(size) * 4 // The sizes of a buffer that doubles until the file fits.
}

// makeReserved also returns how much memory was reserved.
func makeReserved(t *testing.T, content []byte, size Size) (reserved int64, err error) {
	t.Helper()
	limits := testLimits
	limits.Reserve = func(_ context.Context, bytes int64) (func(), error) {
		reserved = bytes
		return func() {}, nil
	}
	_, err = Make(t.Context(), sourceOf(content), size, limits)
	return reserved, err
}

// The app needs to know the memory for the thumbnail too, before it is made.
func TestReserve(t *testing.T) {
	noise := image.NewNRGBA(image.Rect(0, 0, 900, 900))
	for i := range noise.Pix {
		noise.Pix[i] = uint8(rand.Uint32())
	}
	turned := bytes.Join([][]byte{encodePNG(t, noise)[:33], pngChunk("eXIf", exif(binary.LittleEndian, 6)), encodePNG(t, noise)[33:]}, nil)
	for name, content := range map[string][]byte{
		"noise": encodePNG(t, noise), "turned": turned, "jpeg": encodeJPEG(t, halves(900, 900)),
	} {
		for _, width := range []int{10, 900} {
			limits, reserved, released := testLimits, int64(0), 0
			limits.Reserve = func(_ context.Context, bytes int64) (func(), error) {
				reserved = bytes
				return func() { released++ }, nil
			}
			var made *Thumbnail
			var err error
			used := allocated(func() { made, err = Make(t.Context(), sourceOf(content), Size{Width: width}, limits) })
			require.NoError(t, err)
			t.Logf("%s %d: reserved %d, used %d", name, width, reserved, used)
			// An encoder writes to a buffer that grows, so not all of this is used at the same time.
			assert.LessOrEqual(t, used, uint64(reserved)*3/2+1_500_000+growthOfBuffer(len(made.Content)), "%s %d", name, width)
			assert.LessOrEqual(t, reserved, limits.MaxMemory()+OutputMemory(Size{Width: width, Height: width}), name)
			assert.Equal(t, 1, released)
		}
	}

	limits, busy := testLimits, errors.New("no memory is free")
	limits.Reserve = func(context.Context, int64) (func(), error) { return nil, busy }
	var err error
	used := allocated(func() { _, err = Make(t.Context(), sourceOf(turned), Size{Width: 10}, limits) })
	require.ErrorIs(t, err, busy)
	require.NotErrorIs(t, err, ErrSource)
	assert.Less(t, used, uint64(1<<20))
}
