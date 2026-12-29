package schemaservice_test

import (
	"context"
	"os"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/rclonefs"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	schemaservice "github.com/fastschema/fastschema/services/schema"
	"github.com/stretchr/testify/assert"
)

var (
	testCategoryJSON = `{
		"name": "category",
		"namespace": "categories",
		"label_field": "name",
		"fields": [
			{
				"type": "string",
				"name": "name",
				"label": "Name",
				"unique": true,
				"sortable": true
			}
		]
	}`

	testCategoryJSONToImport = `{
		"name": "category_import",
		"namespace": "categories_import",
		"label_field": "name",
		"fields": [
			{
				"type": "string",
				"name": "name",
				"label": "Name",
				"unique": true,
				"sortable": true
			}
		]
	}`
	testBlogJSON = `{
		"name": "blog",
		"namespace": "blogs",
		"label_field": "name",
		"fields": [
			{
				"type": "string",
				"name": "name",
				"label": "Name",
				"sortable": true
			},
			{
				"type": "relation",
				"name": "pair",
				"label": "Pair",
				"optional": true,
				"relation": {
					"schema": "blog",
					"field": "pair",
					"type": "o2o",
					"owner": true,
					"optional": true
				}
			}
		]
	}`
	testTagJSON = `{
		"name": "tag",
		"namespace": "tags",
		"label_field": "name",
		"fields": [
			{
				"type": "string",
				"name": "name",
				"label": "Name",
				"unique": true,
				"sortable": true
			}
		]
	}`

	testBlogJSONFields = map[string]string{
		"description": `{"type": "string","name": "description","label": "Description","sortable": true}`,
		"categories": `{
			"type": "relation",
			"name": "categories",
			"label": "Categories",
			"relation": {
				"schema": "category",
				"field": "blogs",
				"type": "m2m",
				"owner": false,
				"optional": false
			}
		}`,
		"category": `{
			"type": "relation",
			"name": "category",
			"label": "Category",
			"relation": {
				"schema": "category",
				"field": "blogs",
				"type": "o2m",
				"owner": false,
				"optional": false
			}
		}`,
		"note": `{"type": "string","name": "note","label": "Note","sortable": true}`,
		"tags": `{
			"type": "relation",
			"name": "tags",
			"label": "Tags",
			"relation": {
				"schema": "tag",
				"field": "blogs",
				"type": "m2m",
				"owner": false,
				"optional": false
			}
		}`,
	}
)

type testApp struct {
	sb        *schema.Builder
	db        db.Client
	disks     []fs.Disk
	schemaDir string
	reloadFn  func(*db.Changes) error
	log       *logger.MockLogger
}

func (s *testApp) Schema(name string) *schema.Schema {
	return utils.Must(s.sb.Schema(name))
}

func (s *testApp) DB() db.Client {
	return s.db
}

func (s *testApp) SchemaBuilder() *schema.Builder {
	return s.sb
}

func (s *testApp) SystemSchemas() []any {
	return fs.SystemSchemaTypes
}

func (s testApp) Disk(names ...string) fs.Disk {
	return s.disks[0]
}

func (s *testApp) Reload(ctx context.Context, changes *db.Changes) error {
	s.sb = utils.Must(schema.NewBuilderFromDir(s.schemaDir, fs.SystemSchemaTypes...))
	s.db = utils.Must(entdbadapter.NewTestClient(utils.Must(os.MkdirTemp("", "migrations")), s.sb))

	if s.reloadFn != nil {
		return s.reloadFn(changes)
	}

	return nil
}

type testSchemaSeviceConfig struct {
	extraSchemas map[string]string
	schemaDir    string
	reloadFn     func(*db.Changes) error
}

func createSchemaService(t *testing.T, config *testSchemaSeviceConfig) (
	*testApp,
	*schemaservice.SchemaService,
	*restfulresolver.Server,
) {
	var reloadFn func(*db.Changes) error
	schemaDir := t.TempDir()
	schemas := map[string]string{
		"category": testCategoryJSON,
	}

	if config != nil {
		if config.schemaDir != "" {
			schemaDir = config.schemaDir

			// remove all files in schemaDir
			assert.NoError(t, os.RemoveAll(schemaDir))
			assert.NoError(t, os.MkdirAll(schemaDir, 0755))
		}

		for k, v := range config.extraSchemas {
			schemas[k] = v
		}

		reloadFn = config.reloadFn
	}

	for name, content := range schemas {
		utils.WriteFile(schemaDir+"/"+name+".json", content)
	}

	migrationDir := utils.Must(os.MkdirTemp("", "migrations"))
	sb := utils.Must(schema.NewBuilderFromDir(schemaDir, fs.SystemSchemaTypes...))
	db := utils.Must(entdbadapter.NewTestClient(migrationDir, sb))
	disks := utils.Must(rclonefs.NewFromConfig([]*fs.DiskConfig{{
		Name:    "local_test",
		Driver:  "local",
		Root:    t.TempDir(),
		BaseURL: "http://localhost:3000/files",
	}}, t.TempDir()))
	log := logger.CreateMockLogger(true)
	testApp := &testApp{sb: sb, db: db, schemaDir: schemaDir, disks: disks, reloadFn: reloadFn, log: log}
	schemaService := schemaservice.New(testApp)

	resources := fs.NewResourcesManager()
	resources.Group("schema").
		Add(fs.NewResource("list", schemaService.List, &fs.Meta{
			Get: "/",
		})).
		Add(fs.NewResource("create", schemaService.Create, &fs.Meta{
			Post: "/",
		})).
		Add(fs.NewResource("detail", schemaService.Detail, &fs.Meta{
			Get: "/:name",
		})).
		Add(fs.NewResource("update", schemaService.Update, &fs.Meta{
			Put: "/:name",
		})).
		Add(fs.NewResource("delete", schemaService.Delete, &fs.Meta{
			Delete: "/:name",
		})).
		Add(fs.NewResource("import", schemaService.Import, &fs.Meta{
			Post: "/import",
		})).
		Add(fs.NewResource("export", schemaService.Export, &fs.Meta{
			Post: "/export",
		}))

	assert.NoError(t, resources.Init())
	restResolver := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources,
		Logger:          log,
	})

	return testApp, schemaService, restResolver.Server()
}

func TestSchemaService(t *testing.T) {
	testApp, schemaService, server := createSchemaService(t, nil)
	assert.NotNil(t, testApp)
	assert.NotNil(t, schemaService)
	assert.NotNil(t, server)
}

func TestCreateResource(t *testing.T) {
	_, schemaService, _ := createSchemaService(t, nil)
	api := fs.NewResourcesManager().Group("api")
	schemaService.CreateResource(api)
	assert.NotNil(t, api.Find("api.schema.list"))
	assert.NotNil(t, api.Find("api.schema.create"))
	assert.NotNil(t, api.Find("api.schema.detail"))
	assert.NotNil(t, api.Find("api.schema.update"))
	assert.NotNil(t, api.Find("api.schema.delete"))
	assert.NotNil(t, api.Find("api.schema.import"))
	assert.NotNil(t, api.Find("api.schema.export"))
}
