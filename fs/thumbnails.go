package fs

import (
	"context"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// ThumbnailsDir is the directory of a disk that has the thumbnails. Records of files must
// not point into it.
const ThumbnailsDir = ".thumbnails"

// thumbnailTypes are the types of the images that can have thumbnails.
var thumbnailTypes = []string{"image/bmp", "image/gif", "image/jpeg", "image/pjpeg", "image/png", "image/webp"}

// ThumbnailDisk is a disk that can keep thumbnails. This interface is optional for a Disk.
type ThumbnailDisk interface {
	FileOpener

	// PutThumbnail stores a file, so that others can see all of it or nothing.
	PutThumbnail(ctx context.Context, filepath string, content []byte) error
	// DeleteThumbnails deletes a directory in ThumbnailsDir, if it exists.
	DeleteThumbnails(ctx context.Context, dir string) error
}

// CanHaveThumbnails reports whether images of a content type can have thumbnails.
func CanHaveThumbnails(contentType string) bool {
	return slices.Contains(thumbnailTypes, mediaType(contentType))
}

// IsThumbnailPath reports whether a path leads into ThumbnailsDir, also on file systems
// that ignore the case of letters and the dots at the end of a name, and that have streams.
func IsThumbnailPath(name string) bool {
	name = path.Clean("/" + strings.ReplaceAll(name, `\`, "/"))
	for part := range strings.SplitSeq(name, "/") {
		part, _, _ = strings.Cut(part, ":")
		// A part that only has dots and spaces can be the same directory.
		if part = strings.TrimRight(part, ". "); part != "" {
			return strings.EqualFold(part, ThumbnailsDir) || (runtime.GOOS == "windows" && shortThumbnailsDir.MatchString(part))
		}
	}

	return false
}

// shortThumbnailsDir matches the second name that Windows can give to ThumbnailsDir. The
// one with hexadecimal digits is used if there are many similar names.
var shortThumbnailsDir = regexp.MustCompile(`^(?i:thumbn|th[0-9a-f]{4})~[0-9]+$`)
