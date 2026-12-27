package fs

import (
	"context"
	"io"
	"time"
)

const (
	// DefaultLinkLifetime and MaxLinkLifetime are in seconds.
	DefaultLinkLifetime = 600
	MaxLinkLifetime     = 7 * 24 * 60 * 60
)

// GetLinkLifetime returns how long a link to a private file works.
func (sc *StorageConfig) GetLinkLifetime() time.Duration {
	if sc == nil || sc.LinkLifetime <= 0 {
		return DefaultLinkLifetime * time.Second
	}

	return time.Duration(min(sc.LinkLifetime, MaxLinkLifetime)) * time.Second
}

// The interfaces below are optional for a Disk. A private disk needs FileOpener.

// PrivateDisk is a disk whose files have no public URL.
type PrivateDisk interface {
	IsPrivate() bool
}

// IsPrivateDisk reports whether the files of a disk can only be opened with a signed link.
func IsPrivateDisk(disk Disk) bool {
	private, ok := disk.(PrivateDisk)
	return ok && private.IsPrivate()
}

// FileOpener is a disk that can read its files.
type FileOpener interface {
	// OpenFile returns an error that is io/fs.ErrNotExist if there is no such file.
	OpenFile(ctx context.Context, filepath string) (*FileContent, error)
}

// FileContent is the content of a stored file. Nothing is read before Open is called.
type FileContent struct {
	Size    int64
	ModTime time.Time

	// Open returns length bytes from the offset. The context must stay valid until the
	// reader is closed.
	Open func(ctx context.Context, offset, length int64) (io.ReadCloser, error)
}

// FileURLSigner is a disk whose store can send files itself.
type FileURLSigner interface {
	// SignFileURL returns a URL of the store that works for the lifetime, also for
	// clients without a login. The error is errors.ErrUnsupported if the app has to send
	// the file, and io/fs.ErrNotExist if there is no such file.
	SignFileURL(ctx context.Context, filepath string, header FileHeader, lifetime time.Duration) (string, error)
}

// FileHeader has the headers that the store sends with a file.
type FileHeader struct {
	ContentType        string
	ContentDisposition string
	CacheControl       string
}
