package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/fastschema/fastschema/db"
	"github.com/rclone/rclone/lib/diskusage"
)

const (
	// partialExtension is for a file that is not complete.
	partialExtension = ".partial"

	// minFreeSpace stays free on the disk, which the database or the logs may need, too.
	minFreeSpace = 512 << 20
	// spaceInterval is how many bytes are written between two looks at the free space.
	spaceInterval = 32 << 20
)

// ErrNoSpace is the error if the disk is almost full.
var ErrNoSpace = fmt.Errorf("the disk has less than %d MiB of free space", minFreeSpace>>20)

// freeSpace returns the free bytes of the disk with the directory.
var freeSpace = func(dir string) (uint64, error) {
	info, err := diskusage.New(dir)
	return info.Available, err
}

// CheckSpace returns ErrNoSpace if a backup must not begin or go on. A system that cannot
// say how much is free is no reason to stop.
func CheckSpace(dir string) error {
	if free, err := freeSpace(dir); err == nil && free < minFreeSpace {
		return ErrNoSpace
	}

	return nil
}

// CreateFile writes a backup to a new file. The file gets its name when it is complete. If
// there is an error, nothing stays.
func CreateFile(ctx context.Context, path string, client db.Client, options Options) (info *Info, manifest *Manifest, size int64, err error) {
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return nil, nil, 0, errors.Join(fmt.Errorf("the file %s exists", path), err)
	}
	dir := filepath.Dir(path)
	if err := CheckSpace(dir); err != nil {
		return nil, nil, 0, err
	}
	file, err := os.OpenFile(path+partialExtension, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, nil, 0, err
	}
	defer func() {
		if err != nil {
			_ = file.Close() // It can be closed already.
			err = errors.Join(err, os.Remove(file.Name()))
		}
	}()

	out := &fileWriter{ctx: ctx, w: file, dir: dir}
	if info, manifest, err = Create(ctx, out, client, options); err != nil {
		return nil, nil, 0, err
	}
	if err = file.Sync(); err != nil {
		return nil, nil, 0, err
	}
	if err = file.Close(); err != nil {
		return nil, nil, 0, err
	}
	if err = ctx.Err(); err != nil {
		return nil, nil, 0, err
	}
	if err = os.Rename(file.Name(), path); err != nil {
		return nil, nil, 0, err
	}

	return info, manifest, out.written, nil
}

// RemoveFile removes a backup, or what a stopped process has left of it.
func RemoveFile(path string) error {
	var errs []error
	for _, name := range []string{path, path + partialExtension} {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

type fileWriter struct {
	ctx     context.Context
	w       io.Writer
	dir     string
	written int64
	checked int64
}

func (f *fileWriter) Write(data []byte) (int, error) {
	if err := f.ctx.Err(); err != nil {
		return 0, err
	}
	if f.written-f.checked >= spaceInterval {
		if err := CheckSpace(f.dir); err != nil {
			return 0, err
		}
		f.checked = f.written
	}
	n, err := f.w.Write(data)
	f.written += int64(n)

	return n, err
}
