package rclonefs

import (
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fastschema/fastschema/fs"
	rclonefs "github.com/rclone/rclone/fs"
)

func (r *RcloneLocal) IsPrivate() bool {
	return r.config.Private
}

func (r *RcloneS3) IsPrivate() bool {
	return r.config.Private
}

type partReader struct {
	io.Reader
	io.Closer
}

// OpenFile opens a file for reading. A path or a symbolic link that leads out of the root
// is like a file that does not exist.
func (r *RcloneLocal) OpenFile(_ context.Context, name string) (*fs.FileContent, error) {
	name = filepath.FromSlash(strings.TrimLeft(name, "/"))
	if !filepath.IsLocal(name) || strings.ContainsRune(name, 0) {
		return nil, notExist(name, nil)
	}

	root, err := os.OpenRoot(r.config.Root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	info, err := root.Stat(name)
	if errors.Is(err, iofs.ErrPermission) {
		return nil, err
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, notExist(name, err)
	}

	return &fs.FileContent{
		Size:    info.Size(),
		ModTime: info.ModTime(),
		Open: func(_ context.Context, offset, length int64) (io.ReadCloser, error) {
			file, err := os.OpenInRoot(r.config.Root, name)
			if err != nil {
				return nil, err
			}
			if _, err := file.Seek(offset, io.SeekStart); err != nil {
				_ = file.Close()
				return nil, err
			}

			return partReader{io.LimitReader(file, length), file}, nil
		},
	}, nil
}

// OpenFile asks the store for a file. Its content is only requested with Open.
func (r *RcloneS3) OpenFile(ctx context.Context, name string) (*fs.FileContent, error) {
	object, err := r.object(ctx, name)
	if err != nil {
		return nil, err
	}

	return &fs.FileContent{
		Size:    object.Size(),
		ModTime: object.ModTime(ctx),
		Open: func(ctx context.Context, offset, length int64) (io.ReadCloser, error) {
			return object.Open(ctx, &rclonefs.RangeOption{Start: offset, End: offset + length - 1})
		},
	}, nil
}

func (r *RcloneS3) object(ctx context.Context, name string) (rclonefs.Object, error) {
	if !isObjectName(name) {
		return nil, notExist(name, nil)
	}

	object, err := r.NewObject(ctx, name)
	if errors.Is(err, rclonefs.ErrorObjectNotFound) || errors.Is(err, rclonefs.ErrorIsDir) {
		return nil, notExist(name, err)
	}

	return object, err
}

// SignFileURL returns a presigned URL of the store. It fails for a file that the store
// does not have.
func (r *RcloneS3) SignFileURL(
	ctx context.Context,
	name string,
	header fs.FileHeader,
	lifetime time.Duration,
) (string, error) {
	commander, ok := r.Fs.(rclonefs.Commander)
	if r.config.Proxy || !ok {
		return "", errors.ErrUnsupported
	}
	if !isObjectName(name) {
		return "", notExist(name, nil)
	}

	link, err := commander.Command(ctx, "link", []string{name}, map[string]string{
		"expire":                       lifetime.String(),
		"response-content-type":        header.ContentType,
		"response-content-disposition": header.ContentDisposition,
		"response-cache-control":       header.CacheControl,
	})
	if errors.Is(err, rclonefs.ErrorObjectNotFound) || errors.Is(err, rclonefs.ErrorIsDir) {
		return "", notExist(name, err)
	}
	if err != nil {
		return "", err
	}

	text, ok := link.(string)
	if !ok {
		return "", errors.ErrUnsupported
	}

	return text, nil
}

// isObjectName reports whether a name stays in the directory of the disk.
func isObjectName(name string) bool {
	name = strings.TrimLeft(name, "/")
	return name != "." && iofs.ValidPath(name)
}

func notExist(name string, reason error) error {
	if reason == nil {
		return fmt.Errorf("%q: %w", name, iofs.ErrNotExist)
	}

	return fmt.Errorf("%q: %w: %w", name, iofs.ErrNotExist, reason)
}
