package file

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	iofs "io/fs"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// memoryDisk counts what is done with it. Reading a file waits for gate, if it is set.
type memoryDisk struct {
	mu      sync.Mutex
	files   map[string][]byte
	gate    chan struct{}
	reading atomic.Int32 // files that are read now
	peak    atomic.Int32
	opened  atomic.Int32
	stored  atomic.Int32
	putErr  error
}

func (d *memoryDisk) OpenFile(_ context.Context, name string) (*fs.FileContent, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	content, ok := d.files[name]
	if !ok {
		return nil, iofs.ErrNotExist
	}
	return &fs.FileContent{Size: int64(len(content)), Open: func(ctx context.Context, offset, length int64) (io.ReadCloser, error) {
		d.opened.Add(1)
		now := d.reading.Add(1)
		for peak := d.peak.Load(); now > peak && !d.peak.CompareAndSwap(peak, now); peak = d.peak.Load() {
		}
		defer d.reading.Add(-1)
		if d.gate != nil {
			select {
			case <-d.gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return io.NopCloser(bytes.NewReader(content[offset : offset+length])), nil
	}}, nil
}

func (d *memoryDisk) PutThumbnail(_ context.Context, name string, content []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.putErr != nil {
		return d.putErr
	}
	d.stored.Add(1)
	d.files[name] = content
	return nil
}

func (d *memoryDisk) DeleteThumbnails(_ context.Context, dir string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for name := range d.files {
		if strings.HasPrefix(name, dir+"/") {
			delete(d.files, name)
		}
	}
	return nil
}

func (d *memoryDisk) thumbnails() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	count := 0
	for name := range d.files {
		if fs.IsThumbnailPath(name) {
			count++
		}
	}
	return count
}

type jobContext struct {
	fs.Context
	request context.Context
	log     *logger.MockLogger
}

func (c jobContext) Logger() logger.Logger       { return c.log }
func (c jobContext) Done() <-chan struct{}       { return c.request.Done() }
func (c jobContext) Err() error                  { return c.request.Err() }
func (c jobContext) Value(key any) any           { return c.request.Value(key) }
func (c jobContext) Deadline() (time.Time, bool) { return c.request.Deadline() }

type jobTest struct {
	*testing.T
	*thumbnails
	disk    *memoryDisk
	context jobContext
	current func(context.Context, *fs.File) (bool, error)
}

func newJobTest(t *testing.T, files ...string) *jobTest {
	t.Helper()
	config := &fs.ThumbnailsConfig{Sizes: map[string]*fs.ThumbnailSize{"small": {Width: 10}, "large": {Width: 20}}}
	require.NoError(t, config.Prepare())
	disk := &memoryDisk{files: map[string][]byte{}}
	content := new(bytes.Buffer)
	require.NoError(t, png.Encode(content, image.NewGray(image.Rect(0, 0, 50, 50))))
	for _, name := range files {
		disk.files[name] = content.Bytes()
	}
	test := &jobTest{
		T: t, thumbnails: newThumbnails(config), disk: disk,
		context: jobContext{request: t.Context(), log: logger.CreateMockLogger(true)},
		current: func(context.Context, *fs.File) (bool, error) { return true, nil },
	}
	t.Cleanup(func() { test.stop(context.Background()) })
	return test
}

func (t *jobTest) source(path, size string) *thumbnailSource {
	return &thumbnailSource{
		file: &fs.File{Disk: "memory", Path: path}, disk: t.disk, size: t.sizes[size], dir: fs.ThumbnailsDir + "/" + path,
	}
}

func (t *jobTest) get(path, size string) error {
	return t.request(t.context, t.source(path, size), t.current)
}

func TestThumbnailRequestsShareOneJob(t *testing.T) {
	test := newJobTest(t, "a.png")
	test.disk.gate = make(chan struct{})
	var requests sync.WaitGroup
	for range 20 {
		requests.Go(func() { assert.NoError(t, test.get("a.png", "small")) })
	}
	time.Sleep(50 * time.Millisecond)
	close(test.disk.gate)
	requests.Wait()
	assert.Equal(t, int32(1), test.disk.stored.Load())
	assert.Equal(t, int32(2), test.disk.opened.Load(), "once for the header and once for the pixels")

	// Another instance has stored it.
	require.NoError(t, test.get("a.png", "small"))
	assert.Equal(t, int32(1), test.disk.stored.Load())
	require.NoError(t, test.get("a.png", "large"))
	assert.Equal(t, 2, test.disk.thumbnails())
}

func TestThumbnailConcurrency(t *testing.T) {
	names := []string{"a", "b", "c", "d", "e", "f"}
	test := newJobTest(t, names...)
	test.disk.gate = make(chan struct{})
	var requests sync.WaitGroup
	for _, name := range names {
		requests.Go(func() { assert.NoError(t, test.get(name, "small")) })
	}
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, int32(2), test.disk.reading.Load())
	close(test.disk.gate)
	requests.Wait()
	assert.LessOrEqual(t, test.disk.peak.Load(), int32(2))
	assert.Equal(t, 6, test.disk.thumbnails())
}

func TestThumbnailWaitIsLimited(t *testing.T) {
	test := newJobTest(t, "a", "b", "c")
	test.wait = 50 * time.Millisecond
	test.disk.gate = make(chan struct{})
	var requests sync.WaitGroup
	for _, name := range []string{"a", "b", "c"} {
		requests.Go(func() { assert.ErrorIs(t, test.get(name, "small"), errThumbnailBusy) })
	}
	requests.Wait()
	close(test.disk.gate)

	// The work goes on without the requests, and being busy is not remembered.
	assert.Eventually(t, func() bool { return test.disk.thumbnails() == 2 }, 5*time.Second, 5*time.Millisecond)
	test.wait = 5 * time.Second
	for _, name := range []string{"a", "b", "c"} {
		require.NoError(t, test.get(name, "small"))
	}
}

func TestThumbnailFailuresAreRemembered(t *testing.T) {
	test := newJobTest(t, "a.png")
	test.disk.files["bad.png"] = []byte("This is not an image at all.")
	for range 3 {
		require.ErrorIs(t, test.get("bad.png", "small"), errNoThumbnail)
		require.ErrorIs(t, test.get("bad.png", "large"), errNoThumbnail)
	}
	assert.Equal(t, int32(1), test.disk.opened.Load())
	assert.Len(t, test.context.log.Messages, 1)

	test.disk.putErr = errors.New("secret-bucket is read-only")
	for range 3 {
		require.ErrorIs(t, test.get("a.png", "small"), errThumbnailFailed)
	}
	assert.Equal(t, int32(3), test.disk.opened.Load())
	test.disk.putErr = nil
	for key, failure := range test.failed {
		failure.until = time.Now()
		test.failed[key] = failure
	}
	require.NoError(t, test.get("a.png", "small"))

	// A missing file can be uploaded later, and the check for it is cheap.
	require.ErrorIs(t, test.get("missing.png", "small"), iofs.ErrNotExist)
	assert.NotContains(t, test.failed, "memory\nmissing.png")
}

func TestThumbnailMemoryOfFailuresIsLimited(t *testing.T) {
	test := newJobTest(t)
	for i := range maxRemembered + 10 {
		source := &thumbnailSource{file: &fs.File{Path: strings.Repeat("x", i%100) + time.Duration(i).String()}, size: &fs.ThumbnailSize{}}
		_ = test.remember(test.context.log, source, errors.New("failed"))
	}
	assert.LessOrEqual(t, len(test.failed), maxRemembered)
}

// The record can be deleted while the thumbnail is made.
func TestThumbnailOfDeletedFileIsRemoved(t *testing.T) {
	for _, broken := range []error{nil, errors.New("the database is closed")} {
		test := newJobTest(t, "a.png")
		test.current = func(context.Context, *fs.File) (bool, error) {
			assert.Equal(t, 1, test.disk.thumbnails(), "it is checked after the file is stored")
			return false, broken
		}
		err := test.get("a.png", "small")
		require.Error(t, err)
		assert.Equal(t, broken == nil, errors.Is(err, iofs.ErrNotExist))
		assert.Zero(t, test.disk.thumbnails())
	}
}

func TestStopThumbnails(t *testing.T) {
	test := newJobTest(t, "a", "b", "c")
	test.disk.gate = make(chan struct{})
	var requests sync.WaitGroup
	for _, name := range []string{"a", "b", "c"} {
		requests.Go(func() { assert.ErrorIs(t, test.get(name, "small"), errThumbnailBusy) })
	}
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	test.stop(context.Background())
	requests.Wait()
	assert.Less(t, time.Since(start), 5*time.Second)
	require.ErrorIs(t, test.get("a", "small"), errThumbnailBusy)
	assert.Zero(t, test.disk.thumbnails())
	assert.Empty(t, test.failed)
}

func TestThumbnailNames(t *testing.T) {
	size := &fs.ThumbnailSize{Width: 300, Fit: fs.ThumbnailInside}
	assert.Equal(t, "300x0-inside-1", thumbnailSettings(size))
	links, err := newLinker("key", "", time.Minute)
	require.NoError(t, err)
	dir := links.thumbnailDir("2026/01/a.jpg")
	assert.Regexp(t, `^\.thumbnails/[0-9a-f]{2}/[0-9a-f]{30}$`, dir)
	assert.Equal(t, dir, links.thumbnailDir("2026/01/a.jpg"))
	assert.NotEqual(t, dir, links.thumbnailDir("2026/01/b.jpg"))
	otherLinks, err := newLinker("other key", "", time.Minute)
	require.NoError(t, err)
	assert.NotEqual(t, dir, otherLinks.thumbnailDir("2026/01/a.jpg"), "the name cannot be found without the key")
	assert.NotEqual(t, links.key, links.directories)
	assert.True(t, fs.IsThumbnailPath(dir))

	// Names cannot be arranged so that one signature is valid for another file.
	assert.NotEqual(t, thumbnailMode("s", "a", "b", false), thumbnailMode("s", `a""b`, "", false))
	assert.NotEqual(t, thumbnailMode("s", "a", "b", false), thumbnailMode("s", "a", "b", true))
}
