package file

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

// Links to private files are only made for the answers of the content API and of an
// upload, and for code that asks for one. Hooks of the database never see them, so they
// are not in the audit log or in events.

// linker signs and checks the links to private files.
type linker struct {
	key         []byte
	directories []byte // the key for the names of the directories with thumbnails
	base        string // the URL of the route
	thumbnails  string // the URL of the route for thumbnails
	lifetime    time.Duration
	now         func() time.Time
}

// newLinker derives its keys from the key of the app, which also signs access tokens, so
// that no signature of one kind can be used for the other.
func newLinker(appKey, base string, lifetime time.Duration) (*linker, error) {
	if appKey == "" {
		return nil, errors.New("links to private files need APP_KEY")
	}

	key, err := hkdf.Key(sha256.New, []byte(appKey), nil, "fastschema private file link", sha256.Size)
	if err != nil {
		return nil, err
	}

	directories, err := hkdf.Key(sha256.New, []byte(appKey), nil, "fastschema thumbnail directory", sha256.Size)
	if err != nil {
		return nil, err
	}

	return &linker{key: key, directories: directories, base: base, lifetime: lifetime, now: time.Now}, nil
}

func (l *linker) sign(id uuid.UUID, expires int64, download bool) string {
	mode := "view"
	if download {
		mode = "download"
	}

	return l.signMode(id, expires, mode)
}

func (l *linker) signMode(id uuid.UUID, expires int64, mode string) string {
	mac := hmac.New(sha256.New, l.key)
	fmt.Fprintf(mac, "%s\n%d\n%s", id, expires, mode)

	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// link returns a link that works for the lifetime, or up to a quarter less. All links to
// a file are equal during this quarter, so that a browser can reuse the file.
func (l *linker) link(id uuid.UUID, download bool) string {
	expires := l.expiry()

	query := "?expires=" + strconv.FormatInt(expires, 10)
	if download {
		query += "&download=1"
	}

	return l.base + "/" + id.String() + query + "&signature=" + l.sign(id, expires, download)
}

func (l *linker) expiry() int64 {
	step := max(int64(l.lifetime/time.Second)/4, 1)
	return l.now().Add(l.lifetime).Unix() / step * step
}

// check returns the file of a link and the time until the link expires. It does not tell
// what is wrong with a link.
func (l *linker) check(rawID, rawExpires, rawDownload, signature string) (id uuid.UUID, left time.Duration, ok bool) {
	id, expires, ok := parseLink(rawID, rawExpires)
	if !ok {
		return uuid.Nil, 0, false
	}
	if rawDownload != "" && rawDownload != "1" {
		return uuid.Nil, 0, false
	}

	// Whoever may view a file can save it, so a link to view it also works for a download.
	valid := hmac.Equal([]byte(signature), []byte(l.sign(id, expires, false)))
	if rawDownload == "1" && !valid {
		valid = hmac.Equal([]byte(signature), []byte(l.sign(id, expires, true)))
	}

	left = time.Unix(expires, 0).Sub(l.now())

	return id, left, valid && left > 0
}

// parseLink only accepts the form that the app writes.
func parseLink(rawID, rawExpires string) (id uuid.UUID, expires int64, ok bool) {
	id, err := uuid.Parse(rawID)
	if err != nil || id.String() != rawID {
		return uuid.Nil, 0, false
	}

	expires, err = strconv.ParseInt(rawExpires, 10, 64)
	if err != nil || strconv.FormatInt(expires, 10) != rawExpires {
		return uuid.Nil, 0, false
	}

	return id, expires, true
}

// URL returns the address of a file. For a file of a private disk, it is a link that works
// for StorageConfig.LinkLifetime and that everyone who has it can open. The file needs its
// ID, disk and path. The link shows the file, or saves it if download is set.
func (m *FileService) URL(file *fs.File, download bool) (string, error) {
	if file == nil || file.Path == "" {
		return "", errors.New("the file has no path")
	}
	if IsAbsoluteURL(file.Path) {
		return file.Path, nil
	}

	disk := m.Disk(file.Disk)
	if disk == nil {
		return "", fmt.Errorf("the disk %q does not exist", file.Disk)
	}
	if !fs.IsPrivateDisk(disk) {
		return disk.URL(file.Path), nil
	}

	links, err := m.links()
	if err != nil {
		return "", err
	}
	if file.ID == uuid.Nil {
		return "", errors.New("only a saved file can have a link")
	}

	return links.link(file.ID, download), nil
}

// AddLinks sets the URLs of the private files and of the thumbnails in the records of an
// answer, and in their relations. The caller must have checked that the client may read all
// of the records.
func (m *FileService) AddLinks(schemas *schema.Builder, s *schema.Schema, records ...*entity.Entity) error {
	if len(m.privateDisks()) == 0 && m.thumbnails == nil {
		return nil
	}

	links, err := m.links()
	if err != nil {
		return err
	}

	return m.addLinks(links, schemas, s, records)
}

func (m *FileService) addLinks(links *linker, schemas *schema.Builder, s *schema.Schema, records []*entity.Entity) error {
	for _, record := range records {
		if record == nil {
			continue
		}

		if s.Name == "file" {
			m.addLink(links, record)
		}

		for pair := record.First(); pair != nil; pair = pair.Next() {
			var related []*entity.Entity
			switch value := pair.Value.(type) {
			case *entity.Entity:
				related = []*entity.Entity{value}
			case []*entity.Entity:
				related = value
			}

			field := s.Field(pair.Key)
			if len(related) == 0 || field == nil || !field.Type.IsRelationType() || field.Relation == nil {
				continue
			}

			target, err := schemas.Schema(field.Relation.TargetSchemaName)
			if err != nil {
				return err
			}
			if err := m.addLinks(links, schemas, target, related); err != nil {
				return err
			}
		}
	}

	return nil
}

// addLink needs the same fields as the URL of a public file, see FileListHook.
func (m *FileService) addLink(links *linker, file *entity.Entity) {
	path := file.GetString("path")
	if path == "" || IsAbsoluteURL(path) {
		return
	}
	disk := m.Disk(file.GetString("disk"))
	isPrivate := fs.IsPrivateDisk(disk)
	if !isPrivate && m.thumbnails == nil {
		return
	}

	id, err := uuid.Parse(fmt.Sprint(file.ID()))
	if err != nil {
		return
	}
	if isPrivate {
		file.Set("url", links.link(id, false))
	}
	if urls := m.thumbnailURLs(links, disk, id, path, file.GetString("type")); urls != nil {
		file.Set("thumbnails", urls)
	}
}

// privateDisks returns the names of the private disks.
func (m *FileService) privateDisks() []string {
	names := []string{}
	if m.disks == nil {
		return names
	}

	for _, disk := range m.disks() {
		if fs.IsPrivateDisk(disk) {
			names = append(names, disk.Name())
		}
	}

	return names
}

// links returns the linker of the app.
func (m *FileService) links() (*linker, error) {
	if m.newLinks == nil {
		return nil, errors.New("the app has no key for links")
	}

	return m.newLinks()
}
