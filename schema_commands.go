package fastschema

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/joho/godotenv"
)

// ReadSchemaStatus compares the schemas in the database with the schema files. It neither
// starts the app nor changes the database, so it also works before the first start.
func ReadSchemaStatus(ctx context.Context, config *fs.Config) (*schemastore.Status, error) {
	a, client, err := openForSchemas(config)
	if err != nil {
		return nil, err
	}
	defer closeClient(client)

	status, err := schemastore.ReadStatus(ctx, client, a.schemasDir)
	if err != nil {
		return nil, err
	}
	status.Store = a.config.SchemaConfig.Store

	return status, nil
}

// SchemaExport is the result of ExportSchemas.
type SchemaExport struct {
	Version int64
	Schemas int
	Dir     string
	Backup  string // of the files that were replaced, empty if there were none
}

// ExportSchemas writes the schemas of the database to files. The default directory is the
// one of the app, version 0 is the current one. Other schema files in the directory are an
// error, unless they are to be replaced. Like ReadSchemaStatus, it does not start the app.
func ExportSchemas(ctx context.Context, config *fs.Config, dir string, version int64, replace bool) (*SchemaExport, error) {
	a, client, err := openForSchemas(config)
	if err != nil {
		return nil, err
	}
	defer closeClient(client)

	set, version, err := schemastore.ReadVersion(ctx, client, version)
	if err != nil {
		return nil, err
	}

	if dir == "" {
		dir = a.schemasDir
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	files, err := schemastore.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	difference := files.Difference(set)
	if others := slices.Concat(difference.Changed, difference.Removed); len(others) > 0 && !replace {
		return nil, fmt.Errorf("%s has other schema files: %s. Use another directory, or --force to replace them",
			dir, strings.Join(others, ", "))
	}

	backup, _, err := set.WriteDir(dir, nil)
	if err != nil {
		return nil, err
	}

	return &SchemaExport{Version: version, Schemas: len(set), Dir: dir, Backup: backup}, nil
}

// SchemaImport is the result of ImportSchemas.
type SchemaImport struct {
	Version    int64
	Difference schemastore.Difference
}

// ImportSchemas makes the files of a directory the current schemas of the database and
// migrates it. The default directory is the one of the app. Schemas that have no file are
// an error, unless they are to be removed. No server of the app may run.
func ImportSchemas(config *fs.Config, dir string, removeMissing bool) (_ *SchemaImport, err error) {
	a, err := readForSchemas(config)
	if err != nil {
		return nil, err
	}
	if !a.config.SchemaConfig.InDatabase() {
		return nil, fmt.Errorf("SCHEMA_STORE is files: the app uses the files in %s, and the database only has a copy "+
			"of them. Change the files, or set SCHEMA_STORE=database", a.schemasDir)
	}

	if dir == "" {
		dir = a.schemasDir
	}
	set, err := schemastore.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if len(set) == 0 {
		return nil, fmt.Errorf("%s has no schema files", dir)
	}

	schemas := &schemaImport{set: set, removeMissing: removeMissing}
	app, err := newApp(config, schemas)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, app.Shutdown()) }()
	if err := app.finishSchemas(); err != nil {
		return nil, err
	}
	result := &SchemaImport{Difference: schemas.difference}
	if store, ok := app.schemaStore.(*schemastore.Database); ok {
		result.Version = store.Version()
	}

	return result, nil
}

// readForSchemas reads the configuration without creating anything.
func readForSchemas(config *fs.Config) (_ *App, err error) {
	a := &App{config: config.Clone()}
	if a.wd, err = os.Getwd(); err != nil {
		return nil, err
	}
	a.setDirs()
	if !utils.IsFileExists(a.dir) {
		return nil, fmt.Errorf("the app directory %s does not exist", a.dir)
	}
	if envFile := path.Join(a.dataDir, ".env"); utils.IsFileExists(envFile) {
		if err := godotenv.Load(envFile); err != nil {
			return nil, err
		}
	}
	// The files that plugins can use also limit the connection to SQLite.
	if err := a.preparePlugins(); err != nil {
		return nil, err
	}
	if err := a.prepareSchemas(); err != nil {
		return nil, err
	}

	return a, a.prepareDBConfig()
}

// openForSchemas also connects to the database. The client is nil if that is a file that
// does not exist.
func openForSchemas(config *fs.Config) (_ *App, client db.Client, err error) {
	a, err := readForSchemas(config)
	if err != nil {
		return nil, nil, err
	}

	dbConfig := a.config.DBConfig
	if dbConfig.Driver == "sqlite" && !strings.Contains(dbConfig.Name, ":memory:") {
		if _, err := os.Stat(dbConfig.Name); errors.Is(err, os.ErrNotExist) {
			return a, nil, nil
		}
	}
	client, err = connectForSchemas(dbConfig)

	return a, client, err
}

func closeClient(client db.Client) {
	if client != nil {
		_ = client.Close()
	}
}
