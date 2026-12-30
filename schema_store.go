package fastschema

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/hiddenschema"
	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/fastschema/fastschema/schema"
	schemaservice "github.com/fastschema/fastschema/services/schema"
)

func (a *App) createSchemaBuilder() (err error) {
	ctx := context.Background()
	options := schemastore.Options{
		Dir:            a.schemasDir,
		KeepVersions:   a.config.SchemaConfig.Versions(),
		AppVersion:     Version,
		SystemChecksum: schemastore.SystemChecksum(a.SystemSchemas()...),
		Logger:         a.Logger(),
	}
	if a.config.SchemaConfig.InDatabase() {
		return a.openSchemaDatabase(ctx, options)
	}

	a.schemaStore = schemastore.NewFilesWithCopy(options)
	a.schemaBuilder, err = a.newSchemaBuilder(ctx)
	return err
}

func (a *App) newSchemaBuilder(ctx context.Context) (*schema.Builder, error) {
	builder, err := a.schemaStore.Builder(ctx, a.SystemSchemas()...)
	if err != nil {
		return nil, err
	}

	if err := hiddenschema.CheckSchemas(builder); err != nil {
		return nil, err
	}

	return builder, nil
}

// openSchemaDatabase reads the schemas from the database, which needs a connection before
// there is a client for the schemas. It changes no table.
func (a *App) openSchemaDatabase(ctx context.Context, options schemastore.Options) error {
	client := a.DB()
	if client == nil {
		var err error
		if err = a.prepareDBConfig(); err != nil {
			return err
		}
		if a.schemaClient, err = connectForSchemas(a.config.DBConfig); err != nil {
			return err
		}
		client = a.schemaClient
	} else if err := a.checkClientFiles(client); err != nil {
		return err
	}

	store := schemastore.NewDatabase(options)
	a.schemaStore = store
	var err error
	if a.schemaImport != nil {
		err = a.schemaImport.open(ctx, a, store, client)
	} else if err = store.Open(ctx, client); err == nil {
		a.schemaBuilder, err = a.newSchemaBuilder(ctx)
		if err != nil && store.Interrupted() {
			if err = store.GiveUp(ctx, err); err == nil {
				a.schemaBuilder, err = a.newSchemaBuilder(ctx)
			}
		}
	}
	if err != nil && a.schemaImport == nil {
		return fmt.Errorf("the app cannot start with SCHEMA_STORE=database, the tables were not changed: %w%s",
			err, howToRepair(err))
	}

	return err
}

func howToRepair(err error) string {
	var bad *schemastore.BadVersionError
	if !errors.As(err, &bad) {
		return ""
	}

	text := `. "fastschema schema import --dir <directory>" makes schema files the current version`
	if bad.Previous > 0 {
		text += fmt.Sprintf(`, "fastschema schema export --version %d --dir <directory>" writes the version before to files`, bad.Previous)
	}

	return text
}

// connectForSchemas returns a client that only knows the table of the schemas.
func connectForSchemas(config *db.Config) (db.Client, error) {
	builder, err := schema.NewBuilderFromSchemas("", nil, fs.SchemaVersion{})
	if err != nil {
		return nil, err
	}

	return entdbadapter.Connect(config, builder)
}

// startSchemaDatabase creates the client for the schemas of the database.
func (a *App) startSchemaDatabase() error {
	ctx := context.Background()
	store, ok := a.schemaStore.(*schemastore.Database)
	if !ok {
		return errors.New("the schemas are not in the database")
	}

	err := a.migrateToStored(ctx, store)
	if files := store.OtherFiles(); err != nil && len(files) > 0 {
		return fmt.Errorf("%w. The files in %s differ from the schemas in the database: %s. If the files are "+
			`the right ones, for example after a change with an older version of the app, run "fastschema schema import"`,
			err, a.schemasDir, strings.Join(files, ", "))
	}

	return err
}

func (a *App) migrateToStored(ctx context.Context, store *schemastore.Database) error {
	if draft := store.ImportDraft(); draft != nil {
		if err := draft.Commit(ctx, nil); err != nil {
			return err
		}
		if err := a.migrateSchemas(ctx, store.Changes(nil)); err != nil {
			return errors.Join(err, a.undoImport(ctx, store, draft, err))
		}
		return store.Migrated(ctx, a.DB())
	}

	manual := a.schemaImport == nil && a.usesManualMigrations()
	changes := store.Changes(nil)
	if changes == nil && manual {
		return a.startWithoutMigration(ctx, store)
	}

	err := a.migrateSchemas(ctx, changes)
	if err != nil && store.Interrupted() {
		if e := store.GiveUp(ctx, err); e != nil {
			return errors.Join(err, e)
		}
		if a.schemaBuilder, err = a.newSchemaBuilder(ctx); err != nil {
			return err
		}
		err = a.migrateSchemas(ctx, store.Changes(nil))
	}
	if err != nil {
		return err
	}

	return store.Migrated(ctx, a.DB())
}

// undoImport goes back to the schemas from before an import.
func (a *App) undoImport(ctx context.Context, store *schemastore.Database, draft schemastore.Draft, cause error) (err error) {
	if err := draft.Rollback(ctx, cause); err != nil {
		return err
	}
	if a.schemaBuilder, err = a.newSchemaBuilder(ctx); err != nil {
		return err
	}
	if err := a.migrateSchemas(ctx, store.Changes(nil)); err != nil {
		return err
	}

	return store.Migrated(ctx, a.DB())
}

func (a *App) usesManualMigrations() bool {
	config := a.config.DBConfig
	if a.DB() != nil && a.DB().Config() != nil {
		config = a.DB().Config()
	}

	return config != nil && config.MigrationMode == "manual"
}

// startWithoutMigration leaves the tables to the commands for migrations.
func (a *App) startWithoutMigration(ctx context.Context, store *schemastore.Database) (err error) {
	if a.DB() == nil {
		if err := a.schemaClient.Close(); err != nil {
			return err
		}
		a.schemaClient = nil
		if a.config.DB, err = entdbadapter.NewClient(a.config.DBConfig, a.schemaBuilder); err != nil {
			return err
		}
	} else if same, err := sameSchemas(a.DB().SchemaBuilder(), a.schemaBuilder); err != nil {
		return err
	} else if !same {
		return errors.New("the client in Config.DB does not have the schemas of the database, and with manual " +
			"migrations the app cannot change it. Set Config.DBConfig instead")
	}

	// The files are stored by finishSchemas, when the tables exist.
	if store.HasCurrent() {
		return store.Migrated(ctx, a.DB())
	}

	return nil
}

// migrateSchemas replaces the client by one for the current schemas.
func (a *App) migrateSchemas(ctx context.Context, changes *db.Changes) error {
	client := a.DB()
	if client == nil {
		client = a.schemaClient
	} else if changes == nil {
		if same, err := sameSchemas(client.SchemaBuilder(), a.schemaBuilder); err != nil || same {
			return err
		}
	}

	reloaded, err := reloadClient(ctx, client, a.config.DBConfig, a.schemaBuilder, changes)
	if err != nil {
		return err
	}
	a.clientMu.Lock()
	a.config.DB = reloaded
	a.clientMu.Unlock()
	a.schemaClient = nil

	return nil
}

func sameSchemas(a, b *schema.Builder) (bool, error) {
	if a == nil || b == nil {
		return false, nil
	}
	first, err := json.Marshal(a.Schemas())
	if err != nil {
		return false, err
	}
	second, err := json.Marshal(b.Schemas())

	return string(first) == string(second), err
}

// finishSchemas does what the server needs, but not the commands. With manual migrations,
// the table can be missing until now.
func (a *App) finishSchemas() error {
	store, ok := a.schemaStore.(*schemastore.Database)
	if !ok {
		return nil
	}

	if store.Version() == 0 {
		err := store.Migrated(context.Background(), a.DB())
		if errors.Is(err, schemastore.ErrNoTable) {
			return fmt.Errorf(`SCHEMA_STORE=database needs a table: %w. Create it with "fastschema migration generate `+
				`--name schemas" and "fastschema migration up"`, err)
		}
		if err != nil {
			return fmt.Errorf("the schemas cannot be stored in the database: %w", err)
		}
	}
	store.WriteFiles()

	return nil
}

// storeReloadedSchemas follows a reload. The app already uses the new schemas, so an error
// is only logged.
func (a *App) storeReloadedSchemas(ctx context.Context) {
	if a.schemaStore == nil {
		return
	}
	if err := a.schemaStore.Migrated(ctx, a.DB()); err != nil {
		a.Logger().Errorf("the schemas cannot be stored in the database: %s", err.Error())
	}
	if store, ok := a.schemaStore.(*schemastore.Database); ok {
		store.WriteFiles()
	}
}

// schemaImport replaces the schemas of the database at the start.
type schemaImport struct {
	set           schemastore.Set
	removeMissing bool
	difference    schemastore.Difference
}

func (i *schemaImport) open(ctx context.Context, a *App, store *schemastore.Database, client db.Client) (err error) {
	if i.difference, err = store.OpenImport(ctx, client, i.set, i.removeMissing); err != nil {
		return err
	}
	if a.schemaBuilder, err = a.newSchemaBuilder(ctx); err != nil {
		return err
	}

	current, err := store.StoredBuilder(a.SystemSchemas()...)
	if err != nil {
		// The import can be the correction of it.
		if current, err = schema.NewBuilderFromSchemas("", nil); err != nil {
			return err
		}
	}

	if err := schemaservice.CheckJunctionTables(current, a.schemaBuilder); err != nil {
		return err
	}
	if store.ImportDraft() == nil {
		return nil // Nothing changes, or the app can have the names already, with its schemas in files.
	}

	return schemaservice.CheckNames(client, current, a.schemaBuilder, nil)
}
