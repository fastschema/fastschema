package file

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/thumbnail"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/semaphore"
)

func (t *jobTest) setMemory(bytes int64) {
	t.memory = &thumbnailMemory{size: bytes, free: semaphore.NewWeighted(bytes)}
}

// passHeaders lets the headers of files be read, so that the images can be decoded next.
func (t *jobTest) passHeaders(count int) {
	t.Helper()
	require.Eventually(t, func() bool { return int(t.disk.reading.Load()) == count }, 10*time.Second, time.Millisecond)
	for range count {
		t.disk.gate <- struct{}{}
	}
	time.Sleep(50 * time.Millisecond)
}

// Two images need more memory than there is, so the second one waits, although two images
// can be decoded at the same time.
func TestThumbnailMemoryIsShared(t *testing.T) {
	for memory, want := range map[int64]int32{1000: 1, 1 << 30: 2} {
		test := newJobTest(t, "a", "b")
		test.setMemory(memory)
		test.disk.gate = make(chan struct{})
		var requests sync.WaitGroup
		for _, name := range []string{"a", "b"} {
			requests.Go(func() { assert.NoError(t, test.get(name, "small")) })
		}
		test.passHeaders(2)
		assert.Equal(t, want, test.disk.reading.Load())
		close(test.disk.gate)
		requests.Wait()
		assert.True(t, test.memory.free.TryAcquire(memory), "all of it is given back")
	}
}

func TestThumbnailWaitForMemoryIsLimited(t *testing.T) {
	test := newJobTest(t, "a")
	test.setMemory(1000)
	require.True(t, test.memory.free.TryAcquire(1))
	test.queue = 50 * time.Millisecond
	require.ErrorIs(t, test.get("a", "small"), errThumbnailBusy)
	test.waitUntil(0, 0)
	test.memory.free.Release(1)
	require.NoError(t, test.get("a", "small"), "being busy is not remembered")
}

func TestThumbnailMemorySize(t *testing.T) {
	limits := thumbnail.Limits{MaxPixels: 40_000_000}
	small := newThumbnailMemory(map[string]*fs.ThumbnailSize{"a": {Width: 400, Height: 400}}, limits)
	assert.InDelta(t, 491_000_000, small.size, 1_000_000)
	large := newThumbnailMemory(map[string]*fs.ThumbnailSize{"a": {Width: 400, Height: 400}, "b": {Width: 1600, Height: 1600}}, limits)
	assert.Greater(t, large.size, small.size)

	// Memory is only given back at once if it is much, because this takes some time.
	collections := func(bytes int64) uint32 {
		release, err := small.reserve(t.Context(), bytes)
		require.NoError(t, err)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		release()
		runtime.ReadMemStats(&after)
		return after.NumForcedGC - before.NumForcedGC
	}
	assert.Zero(t, collections(1<<20))
	assert.Equal(t, uint32(1), collections(largeThumbnailMemory))
	assert.True(t, small.free.TryAcquire(small.size))
	small.free.Release(small.size)

	// It must be possible to get memory for everything that is accepted.
	release, err := small.reserve(t.Context(), 2*small.size)
	require.NoError(t, err)
	release()
}

// A file that needs too much time would keep a decoder busy again and again.
func TestSlowThumbnailIsRemembered(t *testing.T) {
	test := newJobTest(t, "a")
	test.limits.Timeout = 20 * time.Millisecond
	test.disk.gate = make(chan struct{})
	for range 3 {
		require.ErrorIs(t, test.get("a", "small"), errThumbnailFailed)
	}
	assert.Equal(t, int32(1), test.disk.opened.Load())
	assert.Greater(t, time.Until(test.failed["memory\na"].until), noThumbnailMemory-time.Minute)

	// The store can work again soon.
	test.disk.gate, test.limits.Timeout, test.failed = nil, time.Minute, map[string]thumbnailFailure{}
	test.disk.putErr = context.DeadlineExceeded
	require.ErrorIs(t, test.get("a", "small"), errThumbnailFailed)
	assert.LessOrEqual(t, time.Until(test.failed["memory\na"].until), failedMemory)
}

// The store is not asked for a thumbnail that cannot exist, but a stored one is still sent.
func TestMissingThumbnailsAreRemembered(t *testing.T) {
	test := newJobTest(t)
	test.disk.files["bad.png"] = []byte("This is not an image at all.")
	small, large := test.source("bad.png", "small"), test.source("bad.png", "large")
	require.NoError(t, test.failure(small))
	require.ErrorIs(t, test.get("bad.png", "small"), errNoThumbnail)
	require.ErrorIs(t, test.failure(small), errNoThumbnail)
	require.NoError(t, test.failure(large), "it is not known yet if it is stored")
	require.ErrorIs(t, test.get("bad.png", "large"), errNoThumbnail)
	require.ErrorIs(t, test.failure(large), errNoThumbnail)

	failure := test.failed["memory\nbad.png"]
	failure.until = time.Now()
	test.failed["memory\nbad.png"] = failure
	require.NoError(t, test.failure(small))
}

func (t *jobTest) waitUntil(requests, jobs int) {
	t.Helper()
	require.Eventually(t, func() bool {
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.waiting == requests && len(t.jobs) == jobs
	}, 20*time.Second, time.Millisecond)
}

// Requests for the same thumbnail share a job, and do not stop others until they are very many.
func TestThumbnailRequestsAreLimited(t *testing.T) {
	test := newJobTest(t, "a", "b")
	test.disk.gate = make(chan struct{})
	var requests sync.WaitGroup
	share := func(count int) {
		for range count {
			requests.Go(func() { assert.NoError(t, test.get("a", "small")) })
		}
	}
	share(maxThumbnailJobs + 1)
	test.waitUntil(maxThumbnailJobs+1, 1)
	requests.Go(func() { assert.NoError(t, test.get("b", "small")) })
	test.waitUntil(maxThumbnailJobs+2, 2)

	share(maxThumbnailRequests - maxThumbnailJobs - 2)
	test.waitUntil(maxThumbnailRequests, 2)
	for _, name := range []string{"a", "b"} {
		require.ErrorIs(t, test.get(name, "small"), errThumbnailBusy)
	}
	close(test.disk.gate)
	requests.Wait()
	test.waitUntil(0, 0)
	require.NoError(t, test.get("b", "large"))
}

func TestThumbnailJobsAreLimited(t *testing.T) {
	test := newJobTest(t, "a", "b", "c")
	test.wait, test.disk.gate = 20*time.Millisecond, make(chan struct{})
	for _, name := range []string{"a", "b"} {
		require.ErrorIs(t, test.get(name, "small"), errThumbnailBusy) // They are decoded now.
	}
	for i := range maxThumbnailJobs - 2 {
		source := test.source("missing"+strconv.Itoa(i), "small")
		_, err := test.job(test.context.log, source, test.current)
		require.NoError(t, err)
	}
	test.waitUntil(maxThumbnailJobs-2, maxThumbnailJobs)
	_, err := test.job(test.context.log, test.source("c", "small"), test.current)
	require.ErrorIs(t, err, errThumbnailBusy)
	_, err = test.job(test.context.log, test.source("a", "small"), test.current)
	require.NoError(t, err, "it is the same job")

	close(test.disk.gate)
	test.running.Wait()
	require.NoError(t, test.get("c", "small"))
}

// An image that waits for its turn is not lost when its request ends, but it can not wait
// without end.
func TestThumbnailQueue(t *testing.T) {
	test := newJobTest(t, "a", "b", "c")
	test.wait, test.disk.gate = 20*time.Millisecond, make(chan struct{})
	for _, name := range []string{"a", "b", "c"} {
		require.ErrorIs(t, test.get(name, "small"), errThumbnailBusy)
	}
	close(test.disk.gate)
	test.running.Wait()
	assert.Equal(t, 3, test.disk.thumbnails())

	test = newJobTest(t, "a", "b", "c")
	test.wait, test.disk.gate = 20*time.Millisecond, make(chan struct{})
	for _, name := range []string{"a", "b"} {
		require.ErrorIs(t, test.get(name, "small"), errThumbnailBusy)
	}
	// The two jobs do not read the settings anymore when they read their files.
	require.Eventually(t, func() bool { return test.disk.reading.Load() == 2 }, 10*time.Second, time.Millisecond)
	test.wait, test.queue = 10*time.Second, 20*time.Millisecond
	start := time.Now()
	require.ErrorIs(t, test.get("c", "small"), errThumbnailBusy)
	assert.Less(t, time.Since(start), 5*time.Second)
	close(test.disk.gate)
	test.running.Wait()
	assert.Equal(t, 2, test.disk.thumbnails())
	require.NoError(t, test.get("c", "small"), "being busy is not remembered")
}

// Only one size of a very long image can need too much memory, whatever is asked for first.
func TestTooLargeThumbnailIsRememberedForItsSize(t *testing.T) {
	content := new(bytes.Buffer)
	require.NoError(t, png.Encode(content, image.NewPaletted(image.Rect(0, 0, 300, 65000), color.Palette{color.White, color.Black})))
	for _, order := range [][]string{{"small", "large"}, {"large", "small"}} {
		test := newJobTest(t)
		test.sizes = map[string]*fs.ThumbnailSize{"small": {Width: 60, Height: 60, Fit: "inside"}, "large": {Width: 300, Fit: "inside"}}
		test.limits.MaxPixels = 300 * 65000
		test.memory = newThumbnailMemory(test.sizes, test.limits)
		test.disk.files["long.png"] = content.Bytes()
		for range 2 {
			for _, size := range order {
				if size == "large" {
					require.ErrorIs(t, test.get("long.png", size), errNoThumbnail, order)
					require.ErrorIs(t, test.failure(test.source("long.png", size)), errNoThumbnail)
				} else {
					require.NoError(t, test.get("long.png", size), order)
				}
			}
		}
		assert.Len(t, test.context.log.Messages, 1, "it is tried once")
	}
}
