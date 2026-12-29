package file

import (
	"cmp"
	"context"
	stderrors "errors"
	"fmt"
	iofs "io/fs"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/google/uuid"
)

const (
	// storeLinkLifetime is how long the URL of a store works after a redirect to it.
	storeLinkLifetime = time.Minute
	// redirectMaxAge is shorter, because a browser can use a cached redirect until then.
	redirectMaxAge = 30 * time.Second

	// storeTimeout is for the questions to a store before the file is sent.
	storeTimeout = 15 * time.Second

	unknownContentType = "application/octet-stream"
)

func invalidLink() error {
	return errors.Forbidden("The link is not valid or has expired")
}

// Content sends a file of a private disk. The link is the permission, so the route needs
// no login.
func (m *FileService) Content(c fs.Context, _ any) (*fs.HTTPResponse, error) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "sandbox")
	c.Header("Referrer-Policy", "no-referrer")

	links, err := m.links()
	if err != nil {
		return nil, invalidLink()
	}
	id, left, ok := links.check(c.Arg("id"), c.Arg("expires"), c.Arg("download"), c.Arg("signature"))
	if !ok {
		return nil, invalidLink()
	}

	file, disk, err := m.privateFile(c, id)
	if err != nil {
		return nil, err
	}

	contentType, disposition := contentHeaders(file, c.Arg("download") == "1")
	header := http.Header{}
	header.Set("Content-Type", contentType)
	header.Set("Content-Disposition", disposition)
	header.Set("Cache-Control", cacheControl(left))

	ctx, cancel := context.WithTimeout(c, storeTimeout)
	defer cancel()

	// A signed URL of the store is only for GET, so the app answers other requests.
	if signer, ok := disk.(fs.FileURLSigner); ok && isGet(c) {
		address, err := signer.SignFileURL(ctx, file.Path, fs.FileHeader{
			ContentType:        contentType,
			ContentDisposition: disposition,
			CacheControl:       cacheControl(left),
		}, storeLinkLifetime)
		if err == nil {
			return &fs.HTTPResponse{StatusCode: http.StatusFound, Header: http.Header{
				"Location":      {address},
				"Cache-Control": {cacheControl(min(left, redirectMaxAge))},
			}}, nil
		}
		if !stderrors.Is(err, stderrors.ErrUnsupported) {
			return nil, contentError(c, file, err)
		}
	}

	opener, ok := disk.(fs.FileOpener)
	if !ok {
		return nil, contentError(c, file, stderrors.New("the disk cannot open files"))
	}
	content, err := opener.OpenFile(ctx, file.Path)
	if err != nil {
		return nil, contentError(c, file, err)
	}

	return &fs.HTTPResponse{Header: header, Content: content}, nil
}

// privateFile returns the record of a file. The links are only for private disks.
func (m *FileService) privateFile(c fs.Context, id uuid.UUID) (*fs.File, fs.Disk, error) {
	file, disk, err := m.storedFile(c, id)
	if err == nil && !fs.IsPrivateDisk(disk) {
		err = errors.NotFound("The file does not exist")
	}

	return file, disk, err
}

// storedFile returns the record of a file and its disk. Files that are deleted or in the
// trash do not exist.
func (m *FileService) storedFile(ctx context.Context, id uuid.UUID) (*fs.File, fs.Disk, error) {
	file, err := db.Builder[*fs.File](m.DB()).Where(db.EQ("id", id)).First(ctx)
	if err != nil && !db.IsNotFound(err) {
		return nil, nil, errors.InternalServerError().Wrap(err)
	}

	// Without soft deletes, a query also finds the records that were in the trash before.
	if err == nil && file.DeletedAt == nil && !IsAbsoluteURL(file.Path) {
		if disk := m.Disk(file.Disk); disk != nil {
			return file, disk, nil
		}
	}

	return nil, nil, errors.NotFound("The file does not exist")
}

func isGet(c fs.Context) bool {
	request, ok := c.(interface{ Method() string })
	return !ok || request.Method() == http.MethodGet
}

// contentError logs why a file cannot be read, which can have paths of the server.
func contentError(c fs.Context, file *fs.File, err error) error {
	c.Logger().Errorf("failed to open the file %s of disk %s: %v", file.ID, file.Disk, err)
	if stderrors.Is(err, iofs.ErrNotExist) {
		return errors.NotFound("The file does not exist")
	}

	return errors.InternalServerError("The file could not be read")
}

func cacheControl(maxAge time.Duration) string {
	return fmt.Sprintf("private, max-age=%d", int64(maxAge/time.Second))
}

// inlineTypes are the types, besides audio and video, that a browser may show. Browsers
// do not run anything in them.
var inlineTypes = []string{
	"application/pdf", "image/avif", "image/bmp", "image/gif", "image/jpeg", "image/pjpeg", "image/png",
	"image/vnd.microsoft.icon", "image/webp", "image/x-icon", "text/plain",
}

// contentHeaders returns the type and the disposition of a file. Its name and its type
// come from users.
func contentHeaders(file *fs.File, download bool) (contentType, disposition string) {
	media, _, err := mime.ParseMediaType(file.Type)
	contentType = media
	switch {
	case err != nil || fs.IsActiveContent(media):
		media, contentType = "", unknownContentType
	case media == "text/plain":
		contentType = "text/plain; charset=utf-8"
	}

	disposition = "attachment"
	isInline := slices.Contains(inlineTypes, media) || strings.HasPrefix(media, "audio/") || strings.HasPrefix(media, "video/")
	if isInline && !download && !fs.IsPage(file.Name, media) {
		disposition = "inline"
	}

	if name := safeFileName(file.Name); name != "" {
		disposition = cmp.Or(mime.FormatMediaType(disposition, map[string]string{"filename": name}), disposition)
	}

	return contentType, disposition
}

// safeFileName returns the last part of a name without characters that are not visible,
// which could also show another extension than the real one.
func safeFileName(name string) string {
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar {
			return '_'
		}
		return r
	}, name)
}
