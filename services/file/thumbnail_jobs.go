package file

import (
	"context"
	stderrors "errors"
	"fmt"
	iofs "io/fs"
	"maps"
	"sync"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/thumbnail"
)

const (
	// maxThumbnailSource is more than any photo needs. The time for a file depends on it.
	maxThumbnailSource = 100 << 20
	// thumbnailTimeout is for reading and decoding an image.
	thumbnailTimeout = 30 * time.Second
	// thumbnailWait is how long a request waits for its thumbnail.
	thumbnailWait = 20 * time.Second

	// Images that cannot be decoded are not tried again on every request.
	noThumbnailMemory = 10 * time.Minute
	failedMemory      = time.Minute
	maxRemembered     = 10_000

	// maxThumbnailRequests is how many requests can wait at the same time. Each one keeps a
	// connection open.
	maxThumbnailRequests = 1000
)

var (
	errThumbnailBusy   = stderrors.New("too many thumbnails are being made")
	errThumbnailFailed = stderrors.New("the thumbnail could not be made")
	errNoThumbnail     = stderrors.New("the image cannot have a thumbnail")
	errThumbnailSlow   = stderrors.New("the image needs too much time")
)

// thumbnailExtensions are the types that thumbnails can have.
var thumbnailExtensions = []struct{ extension, contentType string }{
	{".jpg", "image/jpeg"}, {".png", "image/png"},
}

// thumbnails makes the thumbnails of an app.
type thumbnails struct {
	sizes  map[string]*fs.ThumbnailSize
	limits thumbnail.Limits
	wait   time.Duration
	slots  chan struct{} // for each image that is decoded
	memory *thumbnailMemory

	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	stopped bool
	jobs    map[string]*thumbnailJob
	failed  map[string]thumbnailFailure
	waiting int // requests
	running sync.WaitGroup
}

// thumbnailSource is the image and the size of a request.
type thumbnailSource struct {
	file *fs.File
	disk fs.ThumbnailDisk
	size *fs.ThumbnailSize
	dir  string // for all thumbnails of the image
}

// thumbnailJob is shared by all requests for the same thumbnail.
type thumbnailJob struct {
	done chan struct{}
	err  error // valid after done is closed
}

type thumbnailFailure struct {
	err   error
	until time.Time
	// missing has the sizes that are known to be not stored.
	missing map[string]bool
}

type storedThumbnail struct {
	content     *fs.FileContent
	contentType string
}

// newThumbnails returns nil if there is no config.
func newThumbnails(config *fs.ThumbnailsConfig) *thumbnails {
	if config == nil || len(config.Sizes) == 0 {
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	limits := thumbnail.Limits{
		MaxPixels: int64(config.MaxPixels), MaxBytes: maxThumbnailSource, Timeout: thumbnailTimeout,
	}
	return &thumbnails{
		sizes:  config.Sizes,
		limits: limits,
		memory: newThumbnailMemory(config.Sizes, limits),
		wait:   thumbnailWait,
		slots:  make(chan struct{}, max(config.Concurrency, 1)),
		ctx:    ctx,
		cancel: cancel,
		jobs:   map[string]*thumbnailJob{},
		failed: map[string]thumbnailFailure{},
	}
}

func (s *thumbnailSource) path() string {
	return s.dir + "/" + thumbnailSettings(s.size)
}

// key is the same for all sizes of an image.
func (s *thumbnailSource) key() string {
	return s.file.Disk + "\n" + s.file.Path
}

// find opens a stored thumbnail. The error is io/fs.ErrNotExist if there is none.
func (t *thumbnails) find(ctx context.Context, source *thumbnailSource) (*storedThumbnail, error) {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()

	for _, format := range thumbnailExtensions {
		content, err := source.disk.OpenFile(ctx, source.path()+format.extension)
		if err == nil {
			return &storedThumbnail{content, format.contentType}, nil
		}
		if !stderrors.Is(err, iofs.ErrNotExist) {
			return nil, err
		}
	}

	return nil, iofs.ErrNotExist
}

// request waits until a thumbnail is stored. The work goes on if the time of the request is
// over, so that the next one finds the thumbnail.
func (t *thumbnails) request(
	c fs.Context,
	source *thumbnailSource,
	isCurrent func(context.Context, *fs.File) (bool, error),
) error {
	job, err := t.job(c.Logger(), source, isCurrent)
	if err != nil {
		return err
	}
	defer func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.waiting--
	}()

	timer := time.NewTimer(t.wait)
	defer timer.Stop()
	select {
	case <-job.done:
		return job.err
	case <-timer.C:
	case <-c.Done():
	}

	return errThumbnailBusy
}

// failure returns the error of a thumbnail that is known to be missing, so that the store
// is not asked for it again.
func (t *thumbnails) failure(source *thumbnailSource) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if failure, ok := t.failed[source.key()]; ok && failure.missing[thumbnailSettings(source.size)] && time.Now().Before(failure.until) {
		return failure.err
	}

	return nil
}

// job starts the work, or returns the one that is running. The caller waits for it, and has
// to count itself out after that.
func (t *thumbnails) job(
	log logger.Logger,
	source *thumbnailSource,
	isCurrent func(context.Context, *fs.File) (bool, error),
) (*thumbnailJob, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if failure, ok := t.failed[source.key()]; ok && time.Now().Before(failure.until) {
		failure.missing[thumbnailSettings(source.size)] = true
		return nil, failure.err
	}
	if t.waiting >= maxThumbnailRequests {
		return nil, errThumbnailBusy
	}
	key := source.key() + "\n" + thumbnailSettings(source.size)
	if job, ok := t.jobs[key]; ok {
		t.waiting++
		return job, nil
	}
	if t.stopped {
		return nil, errThumbnailBusy
	}

	job := &thumbnailJob{done: make(chan struct{})}
	t.jobs[key] = job
	t.waiting++
	t.running.Go(func() {
		err := t.make(source, isCurrent)
		t.mu.Lock()
		defer t.mu.Unlock()
		job.err = t.remember(log, source, err)
		delete(t.jobs, key)
		close(job.done)
	})

	return job, nil
}

func (t *thumbnails) make(source *thumbnailSource, isCurrent func(context.Context, *fs.File) (bool, error)) error {
	result, err := t.decode(source)
	if err != nil || result == nil {
		return err
	}

	ctx, cancel := context.WithTimeout(t.ctx, storeTimeout)
	defer cancel()
	extension := thumbnailExtensions[0].extension
	for _, format := range thumbnailExtensions {
		if format.contentType == result.Type {
			extension = format.extension
		}
	}
	storeErr := source.disk.PutThumbnail(ctx, source.path()+extension, result.Content)

	// A deleted file must leave no thumbnails. The record is always deleted before them, so
	// either this finds that it is gone, or the deletion finds the new thumbnail.
	current, err := isCurrent(ctx, source.file)
	if err == nil && current {
		return storeErr
	}
	err = stderrors.Join(err, source.disk.DeleteThumbnails(context.WithoutCancel(ctx), source.dir))
	if err == nil {
		err = iofs.ErrNotExist
	}

	return err
}

// decode returns nil if the thumbnail is stored already.
func (t *thumbnails) decode(source *thumbnailSource) (*thumbnail.Thumbnail, error) {
	timer := time.NewTimer(t.wait)
	defer timer.Stop()
	select {
	case t.slots <- struct{}{}:
	case <-timer.C:
		return nil, errThumbnailBusy
	case <-t.ctx.Done():
		return nil, errThumbnailBusy
	}
	defer func() { <-t.slots }()

	// It can be stored since the request has looked for it, also by another instance.
	if _, err := t.find(t.ctx, source); !stderrors.Is(err, iofs.ErrNotExist) {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(t.ctx, storeTimeout)
	defer cancel()
	content, err := source.disk.OpenFile(ctx, source.file.Path)
	if err != nil {
		return nil, err
	}

	limits := t.limits
	limits.Reserve = func(ctx context.Context, bytes int64) (func(), error) {
		ctx, cancel := context.WithTimeout(ctx, t.wait)
		defer cancel()
		release, err := t.memory.reserve(ctx, bytes)
		if err != nil {
			return nil, errThumbnailBusy
		}
		return release, nil
	}
	result, err := thumbnail.Make(
		t.ctx, thumbnail.Source{Size: content.Size, Open: content.Open}, thumbnailSize(source.size), limits,
	)
	if stderrors.Is(err, context.DeadlineExceeded) {
		err = fmt.Errorf("%w: %w", errThumbnailSlow, err)
	}

	return result, err
}

// remember returns the error for the requests. The mutex must be locked.
func (t *thumbnails) remember(log logger.Logger, source *thumbnailSource, err error) error {
	duration := failedMemory
	switch {
	case err == nil, stderrors.Is(err, errThumbnailBusy), stderrors.Is(err, iofs.ErrNotExist):
		return err
	case t.ctx.Err() != nil:
		return errThumbnailBusy
	case stderrors.Is(err, thumbnail.ErrSource):
		log.Infof("the file %s of disk %s has no thumbnails: %v", source.file.ID, source.file.Disk, err)
		err, duration = errNoThumbnail, noThumbnailMemory
	default:
		log.Errorf("failed to make a thumbnail of the file %s of disk %s: %v", source.file.ID, source.file.Disk, err)
		if stderrors.Is(err, errThumbnailSlow) {
			// It would keep a decoder busy for as long again.
			duration = noThumbnailMemory
		}
		err = fmt.Errorf("%w: %w", errThumbnailFailed, err)
	}

	now := time.Now()
	if len(t.failed) >= maxRemembered {
		maps.DeleteFunc(t.failed, func(_ string, failure thumbnailFailure) bool { return now.After(failure.until) })
	}
	if len(t.failed) >= maxRemembered {
		clear(t.failed)
	}
	t.failed[source.key()] = thumbnailFailure{
		err: err, until: now.Add(duration), missing: map[string]bool{thumbnailSettings(source.size): true},
	}

	return err
}

// stop cancels the running work and waits for its end.
func (t *thumbnails) stop(ctx context.Context) {
	t.mu.Lock()
	t.stopped = true
	t.mu.Unlock()
	t.cancel()

	done := make(chan struct{})
	go func() {
		t.running.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}
