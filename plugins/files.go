package plugins

import (
	"context"
	"errors"
	"fmt"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
)

// Files makes the addresses of files for a plugin.
type Files struct {
	app AppLike
}

// URL returns the address of a file. The address of a private file is a link that works
// for a short time, for everyone who has it. The only option is download.
func (f *Files) URL(id any, options ...map[string]any) (string, error) {
	download := false
	for _, option := range options {
		for name, value := range option {
			enabled, ok := value.(bool)
			if name != "download" || !ok {
				return "", errors.New("$files: the only option is download, which is true or false")
			}
			download = enabled
		}
	}

	app, ok := f.app.(interface {
		FileURL(file *fs.File, download bool) (string, error)
	})
	if !ok {
		return "", errors.New("$files: the app has no files")
	}

	file, err := f.file(id)
	if err != nil {
		return "", err
	}

	return app.FileURL(file, download)
}

// Thumbnail returns the address of a small version of an image, like URL. The size is a
// name from the settings of the storage.
func (f *Files) Thumbnail(id any, size string) (string, error) {
	app, ok := f.app.(interface {
		ThumbnailURL(file *fs.File, size string) (string, error)
	})
	if !ok {
		return "", errors.New("$files: the app has no thumbnails")
	}

	file, err := f.file(id)
	if err != nil {
		return "", err
	}

	return app.ThumbnailURL(file, size)
}

func (f *Files) file(id any) (*fs.File, error) {
	file, err := db.Builder[*fs.File](f.app.DB()).Where(db.EQ("id", fmt.Sprint(id))).First(context.Background())
	if err != nil {
		return nil, fmt.Errorf("$files: %w", err)
	}

	return file, nil
}
