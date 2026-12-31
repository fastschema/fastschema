package file

import (
	"context"
	"strings"
	"sync"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/ogen-go/ogen"
)

// IsAbsoluteURL reports whether path is a full http(s) URL. Such a path points
// to an externally hosted file: it must be served verbatim, never prefixed with
// a disk base URL, and has no storage object to delete.
func IsAbsoluteURL(path string) bool {
	return strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://")
}

type AppLike interface {
	DB() db.Client
	Disk(names ...string) fs.Disk
}

type FileService struct {
	DB   func() db.Client
	Disk func(names ...string) fs.Disk

	disks    func() []fs.Disk
	newLinks func() (*linker, error)

	thumbnails *thumbnails // nil if the app has none
}

// privateFilesApp is what an app needs for private disks.
type privateFilesApp interface {
	Disks() []fs.Disk
	Key() string
	Config() *fs.Config
}

func New(app AppLike) *FileService {
	m := &FileService{
		DB:   app.DB,
		Disk: app.Disk,
	}

	if app, ok := app.(privateFilesApp); ok {
		m.disks = app.Disks
		m.newLinks = sync.OnceValues(func() (*linker, error) {
			config := app.Config()
			base := strings.TrimRight(config.BaseURL, "/") + "/" + config.APIBaseName + "/file"
			links, err := newLinker(app.Key(), base+"/content", config.StorageConfig.GetLinkLifetime())
			if err != nil {
				return nil, err
			}
			links.thumbnails = base + "/thumbnail"
			return links, nil
		})
		if config := app.Config(); config != nil && config.StorageConfig != nil {
			m.thumbnails = newThumbnails(config.StorageConfig.Thumbnails)
		}
	}

	return m
}

func (m *FileService) CreateResource(api *fs.Resource) {
	group := api.Group("file").
		Add(fs.NewResource("upload", m.Upload, &fs.Meta{
			Post:               "/upload",
			RequestContentType: "multipart/form-data",
			Args: fs.Args{"disk": {
				Type:        fs.TypeString,
				Description: "The name of the default disk or of a private disk. The default disk is used without it.",
				Example:     "documents",
			}},
			Signatures: fs.Signatures{
				// Files of all form fields are accepted, "file" is the usual name.
				ogen.NewSchema().SetType("object").AddRequiredProperties(
					ogen.NewSchema().SetType("string").SetFormat("binary").AsArray().ToProperty("file"),
				),
				&UploadResponse{},
			},
		})).
		Add(fs.NewResource("delete", m.Delete, &fs.Meta{Delete: "/"})).
		// The handlers check who may use these routes.
		Add(fs.NewResource("disks", m.Disks, &fs.Meta{Get: "/disks", Public: true})).
		Add(fs.NewResource("content", m.Content, &fs.Meta{
			Get:    "/content/:id",
			Public: true,
			Args: fs.Args{
				"id":        fs.CreateArg(fs.TypeUUID, "The ID of the file"),
				"expires":   {Required: true, Type: fs.TypeInt64, Description: "When the link expires, in seconds since 1970"},
				"signature": {Required: true, Type: fs.TypeString, Description: "The signature of the link"},
				"download":  {Type: fs.TypeString, Description: "1 to save the file instead of showing it"},
			},
		}))
	if m.thumbnails != nil {
		group.Add(m.thumbnailResource())
	}
}

// FileListHook sets the URLs of public files. The links to private files are made for the
// answer of a request, see AddLinks.
func (m *FileService) FileListHook(
	ctx context.Context,
	query *db.QueryOption,
	entities []*entity.Entity,
) ([]*entity.Entity, error) {
	if query.Schema == nil {
		return entities, nil
	}

	if query.Schema.Name != "file" {
		return entities, nil
	}

	for _, entity := range entities {
		path := entity.GetString("path")

		if IsAbsoluteURL(path) {
			entity.Set("url", path)
			continue
		}

		disk := m.Disk(entity.GetString("disk"))
		if path != "" && disk != nil && !fs.IsPrivateDisk(disk) {
			entity.Set("url", disk.URL(path))
		}
	}

	return entities, nil
}
