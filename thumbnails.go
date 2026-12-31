package fastschema

import "github.com/fastschema/fastschema/fs"

// ThumbnailURL returns the address of a small version of an image. The size is a name from
// StorageConfig.Thumbnails. The file needs its ID, disk, path and type. For a file of a
// private disk, it is a link that expires, see FileURL.
func (a *App) ThumbnailURL(file *fs.File, size string) (string, error) {
	return a.services.File().ThumbnailURL(file, size)
}

// thumbnailSizes returns nil if the app has no thumbnails.
func (a *App) thumbnailSizes() map[string]*fs.ThumbnailSize {
	if config := a.config.StorageConfig.Thumbnails; config != nil {
		return config.Sizes
	}

	return nil
}
