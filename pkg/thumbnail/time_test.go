package thumbnail

import (
	"context"
	"image"
	"image/color"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slowEnd is a stream whose last bytes come when the time is over.
type slowEnd struct {
	io.ReadCloser

	ctx  context.Context
	left int64
}

func (s *slowEnd) Read(data []byte) (int, error) {
	n, err := s.ReadCloser.Read(data)
	if s.left -= int64(n); s.left == 0 {
		<-s.ctx.Done()
	}
	return n, err
}

// A decoder does not notice the end of the time after it has read everything.
func TestTimeIsCheckedAfterDecoding(t *testing.T) {
	content := encodePNG(t, halves(1000, 1000))
	source, opened := sourceOf(content), 0
	open := source.Open
	source.Open = func(ctx context.Context, offset, length int64) (io.ReadCloser, error) {
		stream, err := open(ctx, offset, length)
		if opened++; opened == 1 {
			return stream, err // for the header
		}
		return &slowEnd{ReadCloser: stream, ctx: ctx, left: length}, err
	}
	limits := testLimits
	limits.Timeout = 500 * time.Millisecond
	var err error
	used := allocated(func() { _, err = Make(t.Context(), source, Size{Width: 1000}, limits) })
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotErrorIs(t, err, ErrSource)
	assert.Equal(t, 2, opened)
	assert.Less(t, used, uint64(6<<20), "4 MB for the image, and nothing for the thumbnail")
}

// Otherwise a busy app would remember good images as too slow.
func TestWaitingForMemoryIsNotCounted(t *testing.T) {
	limits := testLimits
	limits.Timeout = 300 * time.Millisecond
	limits.Reserve = func(context.Context, int64) (func(), error) {
		time.Sleep(2 * limits.Timeout)
		return func() {}, nil
	}
	_, err := Make(t.Context(), sourceOf(encodePNG(t, halves(30, 30))), Size{Width: 10}, limits)
	require.NoError(t, err)
}

// Encoding a large thumbnail can need more time than decoding the image.
func TestTimeOfTheEncoder(t *testing.T) {
	picture := image.NewRGBA(image.Rect(0, 0, 2000, 1000))
	for name, alpha := range map[string]uint8{"jpeg": 255, "png": 9} {
		for i := range picture.Pix {
			picture.Pix[i] = uint8(i*i>>3) % alpha
		}
		for i := 3; i < len(picture.Pix); i += 4 {
			picture.Pix[i] = alpha
		}
		ctx, cancel := context.WithCancel(t.Context())
		file := &reader{ctx: ctx}
		result, err := encode(file, picture)
		require.NoError(t, err)
		assert.Equal(t, "image/"+name, result.Type)

		cancel()
		used := allocated(func() { _, err = encode(file, picture) })
		require.ErrorIs(t, err, context.Canceled, name)
		assert.Less(t, used, uint64(len(result.Content))/2+2_000_000, name)
	}
}

// One size of a very long image can need more than the app can ever reserve, although the
// other sizes are possible.
func TestThumbnailThatNeedsTooMuch(t *testing.T) {
	limits := testLimits
	limits.MaxPixels = 300 * 65000
	content := encodePNG(t, image.NewPaletted(image.Rect(0, 0, 300, 65000), color.Palette{color.White, color.Black}))
	_, err := Make(t.Context(), sourceOf(content), Size{Width: 60, Height: 60}, limits)
	require.NoError(t, err)

	limits.Reserve = func(context.Context, int64) (func(), error) {
		t.Error("it must not be reserved")
		return func() {}, nil
	}
	used := allocated(func() { _, err = Make(t.Context(), sourceOf(content), Size{Width: 300}, limits) })
	require.ErrorIs(t, err, ErrSize)
	require.NotErrorIs(t, err, ErrSource)
	assert.Less(t, used, uint64(1<<20))
}
