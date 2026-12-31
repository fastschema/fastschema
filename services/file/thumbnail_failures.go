package file

import (
	stderrors "errors"
	"fmt"
	iofs "io/fs"
	"maps"
	"time"

	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/thumbnail"
)

const (
	// Images that cannot be decoded are not tried again on every request.
	noThumbnailMemory = 10 * time.Minute
	failedMemory      = time.Minute
	maxRemembered     = 10_000
)

type thumbnailFailure struct {
	err   error
	until time.Time
	// missing has the sizes that are known to be not stored.
	missing map[string]bool
}

// failure returns the error of a thumbnail that is known to be missing, so that the store
// is not asked for it again.
func (t *thumbnails) failure(source *thumbnailSource) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if failure, ok := t.remembered(source); ok && failure.missing[thumbnailSettings(source.size)] {
		return failure.err
	}

	return nil
}

// remembered returns the failure of an image, or of one of its sizes. The mutex must be locked.
func (t *thumbnails) remembered(source *thumbnailSource) (thumbnailFailure, bool) {
	for _, key := range []string{source.key(), source.sizeKey()} {
		if failure, ok := t.failed[key]; ok && time.Now().Before(failure.until) {
			return failure, true
		}
	}

	return thumbnailFailure{}, false
}

// remember returns the error for the requests. The mutex must be locked.
func (t *thumbnails) remember(log logger.Logger, source *thumbnailSource, err error) error {
	duration, key := failedMemory, source.key()
	switch {
	case err == nil, stderrors.Is(err, errThumbnailBusy), stderrors.Is(err, iofs.ErrNotExist):
		return err
	case t.ctx.Err() != nil:
		return errThumbnailBusy
	case stderrors.Is(err, thumbnail.ErrSource):
		log.Infof("the file %s of disk %s has no thumbnails: %v", source.file.ID, source.file.Disk, err)
		err, duration = errNoThumbnail, noThumbnailMemory
	case stderrors.Is(err, thumbnail.ErrSize):
		log.Infof("the file %s of disk %s has no thumbnail of one size: %v", source.file.ID, source.file.Disk, err)
		err, duration, key = errNoThumbnail, noThumbnailMemory, source.sizeKey()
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
	t.failed[key] = thumbnailFailure{
		err: err, until: now.Add(duration), missing: map[string]bool{thumbnailSettings(source.size): true},
	}

	return err
}
