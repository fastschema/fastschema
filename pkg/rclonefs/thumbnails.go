package rclonefs

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"

	rclonefs "github.com/rclone/rclone/fs"
)

// PutThumbnail writes to another name first, because a file that is only written in part
// would be sent to clients, also after the app was killed.
func (r *RcloneLocal) PutThumbnail(_ context.Context, name string, content []byte) (err error) {
	root, err := os.OpenRoot(r.config.Root)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	name = filepath.FromSlash(name)
	if err := root.MkdirAll(filepath.Dir(name), os.ModePerm); err != nil {
		return err
	}

	temporary := name + "." + rand.Text() + ".tmp"
	if err := root.WriteFile(temporary, content, 0o666); err != nil {
		_ = root.Remove(temporary)
		return err
	}
	if err := root.Rename(temporary, name); err != nil {
		_ = root.Remove(temporary)
		// Windows does not replace a file that is open. Another instance has stored the same.
		if _, statErr := root.Stat(name); statErr == nil {
			return nil
		}
		return err
	}

	return nil
}

// PutThumbnail needs no other name, because an object only exists when all of it is stored.
func (r *RcloneS3) PutThumbnail(ctx context.Context, name string, content []byte) error {
	_, err := r.PutReader(ctx, bytes.NewReader(content), uint64(len(content)), "", name)
	return err
}

// DeleteThumbnails deletes the files of a directory and the directory.
func (r *BaseRcloneDisk) DeleteThumbnails(ctx context.Context, dir string) error {
	entries, err := r.List(ctx, dir)
	if errors.Is(err, rclonefs.ErrorDirNotFound) {
		return nil
	}
	if err != nil {
		return err
	}

	var failed error
	for _, entry := range entries {
		if object, ok := entry.(rclonefs.Object); ok {
			// Another request can delete the same file.
			if err := object.Remove(ctx); err != nil && !errors.Is(err, os.ErrNotExist) {
				failed = errors.Join(failed, err)
			}
		}
	}
	if failed != nil {
		return failed
	}

	// A new file can be in the directory again. Whoever writes it checks if the image still
	// exists.
	_ = r.Rmdir(ctx, dir)

	return nil
}
