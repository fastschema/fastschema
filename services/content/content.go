package contentservice

import (
	"fmt"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/hiddenschema"
	"github.com/fastschema/fastschema/schema"
	fileservice "github.com/fastschema/fastschema/services/file"
	versionservice "github.com/fastschema/fastschema/services/version"
)

type AppLike interface {
	DB() db.Client
	Disk(names ...string) fs.Disk
}

type ContentService struct {
	DB   func() db.Client
	Disk func(names ...string) fs.Disk

	files    *fileservice.FileService
	versions *versionservice.VersionService
}

func New(app AppLike) *ContentService {
	return &ContentService{
		DB:   app.DB,
		Disk: app.Disk,

		files: fileservice.New(app),
	}
}

// addFileLinks completes the private files of an answer. The access to the records and
// to their relations must be checked.
func (cs *ContentService) addFileLinks(s *schema.Schema, records ...*entity.Entity) error {
	if cs.files == nil {
		return nil
	}
	if err := cs.files.AddLinks(cs.DB().SchemaBuilder(), s, records...); err != nil {
		return errors.InternalServerError().Wrap(err)
	}

	return nil
}

var schemaArgs = fs.Args{
	"schema": {
		Required:    true,
		Type:        fs.TypeString,
		Description: "The schema name",
	},
}

func (cs *ContentService) CreateResource(api *fs.Resource) {
	content := api.Group("content", &fs.Meta{Prefix: "/content/:schema", Args: schemaArgs})
	content.
		Add(fs.NewResource("list", cs.List, &fs.Meta{
			Get: "/",
		})).
		Add(fs.NewResource("detail", cs.Detail, &fs.Meta{
			Get:  "/:id",
			Args: fs.Args{"id": fs.CreateArg(fs.TypeString, "The content ID")},
		})).
		Add(fs.NewResource("create", cs.Create, &fs.Meta{Post: "/"})).
		Add(fs.NewResource("bulk-update", cs.BulkUpdate, &fs.Meta{
			Put: "/update",
		})).
		Add(fs.NewResource("update", cs.Update, &fs.Meta{
			Put:  "/:id",
			Args: fs.Args{"id": fs.CreateArg(fs.TypeString, "The content ID")},
		})).
		Add(fs.NewResource("bulk-delete", cs.BulkDelete, &fs.Meta{
			Delete: "/delete",
		})).
		Add(fs.NewResource("delete", cs.Delete, &fs.Meta{
			Delete: "/:id",
			Args:   fs.Args{"id": fs.CreateArg(fs.TypeString, "The content ID")},
		}))
	cs.addVersionResources(content)
}

// model returns the model of a schema in the URL.
func (cs *ContentService) model(name string) (db.Model, error) {
	if hiddenschema.Is(name) {
		return nil, fmt.Errorf("model %s not found", name)
	}

	return cs.DB().Model(name)
}

// queryError returns the error for a query. Errors with a status, such as those of an
// invalid sort option or of a hook, are kept.
func queryError(err error) error {
	if db.IsNotFound(err) {
		return errors.NotFound(err.Error())
	}

	var statusError *errors.Error
	if errors.As(err, &statusError) && statusError.Status != 0 {
		return err
	}

	return errors.InternalServerError().Wrap(err)
}

func parseIDArg(s *schema.Schema, rawID string) (any, error) {
	if rawID == "" {
		return nil, errors.BadRequest("missing id")
	}

	if s == nil {
		return rawID, nil
	}

	idField := s.PrimaryField()
	if idField == nil {
		return rawID, nil
	}

	return schema.StringToFieldValue[any](idField, rawID)
}
