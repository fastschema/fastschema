package schemaservice

import (
	"context"
	"sync"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/fastschema/fastschema/schema"
	versionservice "github.com/fastschema/fastschema/services/version"
)

type AppLike interface {
	DB() db.Client
	Reload(ctx context.Context, changes *db.Changes) error
	SchemaBuilder() *schema.Builder
	Disk(names ...string) fs.Disk
	SystemSchemas() []any
}

type SchemaService struct {
	app      AppLike
	mu       sync.Mutex // held while the schemas are changed
	versions *versionservice.VersionService
}

func New(app AppLike) *SchemaService {
	return &SchemaService{app: app, versions: versionservice.New(nil)}
}

// UseVersions sets the service that knows which fields versions store.
func (ss *SchemaService) UseVersions(versions *versionservice.VersionService) {
	ss.versions = versions
}

// store returns the store of the app. An app without one has its schemas in files.
func (ss *SchemaService) store() schemastore.Store {
	if app, ok := ss.app.(interface{ SchemaStore() schemastore.Store }); ok {
		return app.SchemaStore()
	}

	return schemastore.NewFiles(ss.app.SchemaBuilder().Dir())
}

func (ss *SchemaService) CreateResource(api *fs.Resource) {
	api.Group("schema").
		Add(fs.NewResource("list", ss.List, &fs.Meta{Get: "/"})).
		Add(fs.NewResource("create", ss.Create, &fs.Meta{Post: "/"})).
		Add(fs.NewResource("detail", ss.Detail, &fs.Meta{
			Get:  "/:name",
			Args: fs.Args{"name": fs.CreateArg(fs.TypeString, "The schema name")},
		})).
		Add(fs.NewResource("update", ss.Update, &fs.Meta{
			Put:  "/:name",
			Args: fs.Args{"name": fs.CreateArg(fs.TypeString, "The schema name")},
		})).
		Add(fs.NewResource("delete", ss.Delete, &fs.Meta{
			Delete: "/:name",
			Args:   fs.Args{"name": fs.CreateArg(fs.TypeString, "The schema name")},
		})).
		Add(fs.NewResource("import", ss.Import, &fs.Meta{Post: "/import"})).
		Add(fs.NewResource("export", ss.Export, &fs.Meta{Post: "/export"}))
}
