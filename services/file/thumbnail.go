package file

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	stderrors "errors"
	"fmt"
	iofs "io/fs"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/google/uuid"
)

const (
	// thumbnailMaxAge is for the thumbnails of public files. Their URLs change with the
	// settings of the size and with the path of the file.
	thumbnailMaxAge = 30 * 24 * time.Hour
	// oldThumbnailMaxAge is for URLs that were made with other settings.
	oldThumbnailMaxAge = 5 * time.Minute

	// thumbnailVersion is a part of the names of the stored files. Another number makes all
	// thumbnails again.
	thumbnailVersion = 1
)

func (m *FileService) thumbnailResource() *fs.Resource {
	return fs.NewResource("thumbnail", m.Thumbnail, &fs.Meta{
		Get: "/thumbnail/:id/:size",
		// The signature is the permission.
		Public: true,
		Args: fs.Args{
			"id":        fs.CreateArg(fs.TypeUUID, "The ID of the image"),
			"size":      fs.CreateArg(fs.TypeString, "The name of the size"),
			"signature": {Required: true, Type: fs.TypeString, Description: "The signature of the link"},
			"expires":   {Type: fs.TypeInt64, Description: "When the link to a private image expires, in seconds since 1970"},
			"v":         {Type: fs.TypeString, Description: "The settings of the size, for caches"},
		},
	})
}

// thumbnailSettings is the name of the stored file without its extension.
func thumbnailSettings(size *fs.ThumbnailSize) string {
	return fmt.Sprintf("%dx%d-%s-%d", size.Width, size.Height, size.Fit, thumbnailVersion)
}

// thumbnailDir returns the directory for all thumbnails of a file. Its name needs the key of
// the app, so that nobody can find or choose the address of a copy on a public disk.
func (l *linker) thumbnailDir(path string) string {
	mac := hmac.New(sha256.New, l.directories)
	mac.Write([]byte(path))
	name := hex.EncodeToString(mac.Sum(nil)[:16])

	return fs.ThumbnailsDir + "/" + name[:2] + "/" + name[2:]
}

// thumbnailMode is what the signature is for, besides the file and the expiry. A link to a
// public image has no expiry, so it is only valid for the path that the file has now.
func thumbnailMode(size, disk, path string, isPrivate bool) string {
	if isPrivate {
		return "thumbnail " + size
	}

	return "public thumbnail " + size + "\n" + strconv.Quote(disk) + strconv.Quote(path)
}

func (l *linker) thumbnailLink(
	id uuid.UUID,
	name, disk, path string,
	size *fs.ThumbnailSize,
	isPrivate bool,
) string {
	mode, query, expires := thumbnailMode(name, disk, path, isPrivate), "?v="+url.QueryEscape(thumbnailSettings(size)), int64(0)
	if isPrivate {
		expires = l.expiry()
		query = "?expires=" + strconv.FormatInt(expires, 10)
	}

	return l.thumbnails + "/" + id.String() + "/" + name + query + "&signature=" + l.signMode(id, expires, mode)
}

// thumbnailURLs returns the links to all sizes, or nil if the file has no thumbnails. It
// only uses the record of the file.
func (m *FileService) thumbnailURLs(links *linker, disk fs.Disk, id uuid.UUID, path, contentType string) map[string]string {
	if !m.hasThumbnails(disk, path, contentType) {
		return nil
	}

	urls := make(map[string]string, len(m.thumbnails.sizes))
	for name, size := range m.thumbnails.sizes {
		urls[name] = links.thumbnailLink(id, name, disk.Name(), path, size, fs.IsPrivateDisk(disk))
	}

	return urls
}

func (m *FileService) hasThumbnails(disk fs.Disk, path, contentType string) bool {
	if m.thumbnails == nil || path == "" || IsAbsoluteURL(path) || fs.IsThumbnailPath(path) {
		return false
	}
	_, ok := disk.(fs.ThumbnailDisk)

	return ok && fs.CanHaveThumbnails(contentType)
}

// addThumbnails sets the links of a file that the client may read.
func (m *FileService) addThumbnails(file *fs.File) error {
	if m.thumbnails == nil {
		return nil
	}

	links, err := m.links()
	if err != nil {
		return err
	}
	file.Thumbnails = m.thumbnailURLs(links, m.Disk(file.Disk), file.ID, file.Path, file.Type)

	return nil
}

// ThumbnailURL returns the address of a small version of an image. The size is a name from
// StorageConfig.Thumbnails. The file needs its ID, disk, path and type. For a file of a
// private disk, it is a link like the one of URL.
func (m *FileService) ThumbnailURL(file *fs.File, size string) (string, error) {
	if m.thumbnails == nil {
		return "", stderrors.New("the app has no thumbnails, see thumbnails in the storage config")
	}
	settings, ok := m.thumbnails.sizes[size]
	if !ok {
		return "", fmt.Errorf("there is no thumbnail size %q", size)
	}
	if file == nil || file.ID == uuid.Nil {
		return "", stderrors.New("only a saved file can have thumbnails")
	}
	disk := m.Disk(file.Disk)
	if !m.hasThumbnails(disk, file.Path, file.Type) {
		return "", stderrors.New("only a stored image can have thumbnails")
	}

	links, err := m.links()
	if err != nil {
		return "", err
	}

	return links.thumbnailLink(file.ID, size, disk.Name(), file.Path, settings, fs.IsPrivateDisk(disk)), nil
}

// Thumbnail sends a small version of an image. It is made if it is not stored yet.
func (m *FileService) Thumbnail(c fs.Context, _ any) (*fs.HTTPResponse, error) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "sandbox")
	c.Header("Referrer-Policy", "no-referrer")

	source, caching, err := m.thumbnailSource(c)
	if err != nil {
		return nil, err
	}

	if err := m.thumbnails.failure(source); err != nil {
		return nil, thumbnailError(c, source.file, err)
	}
	stored, err := m.thumbnails.find(c, source)
	if stderrors.Is(err, iofs.ErrNotExist) {
		if err = m.thumbnails.request(c, source, m.isCurrent); err == nil {
			stored, err = m.thumbnails.find(c, source)
		}
	}
	if err != nil {
		return nil, thumbnailError(c, source.file, err)
	}

	return &fs.HTTPResponse{Content: stored.content, Header: http.Header{
		"Content-Type":        {stored.contentType},
		"Content-Disposition": {"inline"},
		"Cache-Control":       {caching},
	}}, nil
}

// thumbnailSource checks a link and returns the image that it is for, and how long clients
// may keep the thumbnail.
func (m *FileService) thumbnailSource(c fs.Context) (*thumbnailSource, string, error) {
	links, err := m.links()
	if err != nil {
		return nil, "", invalidLink()
	}

	name, signature := c.Arg("size"), []byte(c.Arg("signature"))
	expires, isPrivate := c.Args()["expires"]
	id, expiry, ok := parseLink(c.Arg("id"), cmp.Or(expires, "0"))
	left := time.Unix(expiry, 0).Sub(links.now())
	if isPrivate {
		ok = ok && left > 0 && hmac.Equal(signature, []byte(links.signMode(id, expiry, thumbnailMode(name, "", "", true))))
	}
	if !ok {
		return nil, "", invalidLink()
	}

	file, disk, err := m.storedFile(c, id)
	if err != nil {
		return nil, "", err
	}
	// The record is needed to check a link without expiry. One text for all reasons does not
	// tell which files exist.
	notFound := errors.NotFound("The file does not exist")
	if isPrivate != fs.IsPrivateDisk(disk) {
		return nil, "", notFound
	}
	if !isPrivate {
		mode := thumbnailMode(name, disk.Name(), file.Path, false)
		if !hmac.Equal(signature, []byte(links.signMode(id, 0, mode))) {
			return nil, "", notFound
		}
	}

	size, hasSize := m.thumbnails.sizes[name]
	store, canStore := disk.(fs.ThumbnailDisk)
	if !hasSize || !canStore || fs.IsThumbnailPath(file.Path) {
		return nil, "", notFound
	}

	source := &thumbnailSource{file: file, disk: store, size: size, dir: links.thumbnailDir(file.Path)}
	switch {
	case isPrivate:
		return source, cacheControl(left), nil
	case c.Arg("v") == thumbnailSettings(size):
		return source, publicCacheControl(thumbnailMaxAge), nil
	default:
		return source, publicCacheControl(oldThumbnailMaxAge), nil
	}
}

func publicCacheControl(maxAge time.Duration) string {
	return fmt.Sprintf("public, max-age=%d", int64(maxAge/time.Second))
}

func thumbnailError(c fs.Context, file *fs.File, err error) error {
	switch {
	case stderrors.Is(err, errThumbnailBusy):
		c.Header("Retry-After", "5")
		return errors.ServiceUnavailable("The thumbnail is not ready yet")
	case stderrors.Is(err, errNoThumbnail):
		return errors.UnprocessableEntity("The image cannot have a thumbnail")
	case stderrors.Is(err, errThumbnailFailed):
		return errors.InternalServerError("The thumbnail could not be made") // It is in the log.
	default:
		return contentError(c, file, err)
	}
}

// isCurrent reports whether the record of a file still has the same content.
func (m *FileService) isCurrent(ctx context.Context, file *fs.File) (bool, error) {
	current, _, err := m.storedFile(ctx, file.ID)
	if err != nil {
		var status *errors.Error
		if stderrors.As(err, &status) && status.Status == http.StatusNotFound {
			return false, nil
		}
		return false, err
	}

	return current.Disk == file.Disk && current.Path == file.Path, nil
}

// DeleteThumbnails deletes the thumbnails of files whose records are deleted, with all
// settings that their sizes ever had.
func (m *FileService) DeleteThumbnails(c fs.Context, files []*fs.File) error {
	if m == nil || m.thumbnails == nil {
		return nil
	}
	links, err := m.links()
	if err != nil {
		return errors.InternalServerError("Failed to delete the thumbnails: %s", err)
	}

	failed := 0
	for _, file := range files {
		disk, ok := m.Disk(file.Disk).(fs.ThumbnailDisk)
		if !ok || file.Path == "" || IsAbsoluteURL(file.Path) {
			continue
		}
		if err := disk.DeleteThumbnails(c, links.thumbnailDir(file.Path)); err != nil {
			c.Logger().Errorf("Failed to delete the thumbnails of file %s of disk %s: %s", file.Path, file.Disk, err)
			failed++
		}
	}
	if failed > 0 {
		return errors.InternalServerError("Failed to delete the thumbnails of %d of %d files", failed, len(files))
	}

	return nil
}

// StopThumbnails ends the work on thumbnails that no request waits for.
func (m *FileService) StopThumbnails(ctx context.Context) {
	if m.thumbnails != nil {
		m.thumbnails.stop(ctx)
	}
}
