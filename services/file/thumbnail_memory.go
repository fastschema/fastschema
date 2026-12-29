package file

import (
	"context"
	"runtime/debug"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/thumbnail"
	"golang.org/x/sync/semaphore"
)

// largeThumbnailMemory is the memory of an image that is given back to the system at once.
// Otherwise the next image would get new memory while this one is not collected yet.
const largeThumbnailMemory = 64 << 20

// thumbnailMemory bounds the memory of all images that are decoded at the same time. It is
// enough for the largest image, so small ones share it and large ones wait for each other.
type thumbnailMemory struct {
	size int64
	free *semaphore.Weighted
}

func newThumbnailMemory(sizes map[string]*fs.ThumbnailSize, limits thumbnail.Limits) *thumbnailMemory {
	output := int64(0)
	for _, size := range sizes {
		output = max(output, thumbnail.OutputMemory(thumbnailSize(size)))
	}
	total := limits.MaxMemory() + output

	return &thumbnailMemory{size: total, free: semaphore.NewWeighted(total)}
}

func (m *thumbnailMemory) reserve(ctx context.Context, bytes int64) (release func(), err error) {
	bytes = min(bytes, m.size)
	if err := m.free.Acquire(ctx, bytes); err != nil {
		return nil, err
	}

	return func() {
		if bytes >= largeThumbnailMemory {
			debug.FreeOSMemory()
		}
		m.free.Release(bytes)
	}, nil
}

func thumbnailSize(size *fs.ThumbnailSize) thumbnail.Size {
	return thumbnail.Size{Width: size.Width, Height: size.Height, Cover: size.Fit == fs.ThumbnailCover}
}
