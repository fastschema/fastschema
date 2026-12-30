package fastschema

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/backup"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/hiddenschema"
	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/fastschema/fastschema/schema"
	schemaservice "github.com/fastschema/fastschema/services/schema"
)

// DiskFiles tells how many files the records of a disk need.
type DiskFiles struct {
	Disk  string
	Files int64
	// Missing is true if the app has no disk with the name.
	Missing bool
}

// BackupRestore is the result of RestoreBackup.
type BackupRestore struct {
	BackupSummary

	// Disks has the files whose content must be copied, because it is not in a backup.
	Disks []DiskFiles
	// Webhooks is how many webhooks were turned off.
	Webhooks int64
	// SchemasDir is where the schemas were written, empty if they are in the database.
	SchemasDir string
	Notes      []string
}

// RestoreBackup writes a backup to the database of the app, which must be empty. It can be
// of another kind than the one of the backup. No server of the app may run.
//
// The backup is read completely before anything is written. If there is an error after that,
// the database cannot be used by the app, and the error says so. What others write to the
// database meanwhile is never deleted.
func RestoreBackup(ctx context.Context, config *fs.Config, file, passphrase string) (_ *BackupRestore, err error) {
	a, err := readForBackup(config)
	if err != nil {
		return nil, err
	}
	info, err := readBackupInfo(file, passphrase)
	if err != nil {
		return nil, err
	}
	set, builder, err := a.schemasOfBackup(info)
	if err != nil {
		return nil, err
	}

	created := a.checkDatabaseFile() != nil
	client, err := a.connectForRestore(builder)
	if err != nil {
		return nil, err
	}
	restore := &backup.Restore{
		Open:       func() (io.ReadCloser, error) { return os.Open(file) },
		Passphrase: passphrase, Client: client,
	}
	claimed := false
	defer func() {
		// Another app can use the file since it exists.
		remove := err != nil && created && !claimed && a.claimDatabase(ctx, client) == nil
		// It is another client after the migration.
		err = errors.Join(err, restore.Client.Close())
		if remove {
			for _, suffix := range []string{"-wal", "-shm", ""} {
				_ = os.Remove(a.config.DBConfig.Name + suffix)
			}
		}
	}()

	empty, err := schema.NewBuilderFromSchemas("", nil)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(schemaservice.CheckJunctionTables(empty, builder), schemaservice.CheckNames(client, empty, builder, nil)); err != nil {
		return nil, err
	}
	if err := backup.CheckEmpty(ctx, client, false); err != nil {
		return nil, err
	}
	result := &BackupRestore{BackupSummary: BackupSummary{Info: info}}
	if result.Manifest, err = restore.Check(); err != nil {
		return nil, err
	}

	claimed = true
	if err := a.claimDatabase(ctx, client); err != nil {
		return nil, fmt.Errorf("nothing was written, because something else has used the database during the check of the backup: %w", err)
	}
	if err := a.writeBackup(ctx, restore, builder, set, result); err != nil {
		if e := ctx.Err(); e != nil && !errors.Is(err, e) {
			err = errors.Join(e, err) // The driver of SQLite has its own error.
		}
		return nil, fmt.Errorf("the restore has failed and the database is incomplete, so the app does not start with it. "+
			"It was empty before. Restore the backup again into a new, empty database: %w", err)
	}
	result.Notes = restore.Notes

	return result, nil
}

func markRestore(ctx context.Context, client db.Client, running bool) error {
	marker, ok := client.(interface {
		MarkRestore(ctx context.Context, running bool) error
	})
	if !ok {
		return fmt.Errorf("a restore needs the client of the app and not %T", client)
	}

	return marker.MarkRestore(ctx, running)
}

// claimDatabase makes sure that only this restore uses the database. The marker comes first:
// no app can start and no other restore can begin with it. Without an error, there is
// nothing but the marker.
func (a *App) claimDatabase(ctx context.Context, client db.Client) error {
	ctx = context.WithoutCancel(ctx) // The marker must not stay alone.
	if err := markRestore(ctx, client, true); err != nil {
		return err
	}
	err := errors.Join(a.checkDatabaseFile(), backup.CheckEmpty(ctx, client, true))
	if err != nil {
		err = errors.Join(err, markRestore(ctx, client, false))
	}

	return err
}

func (a *App) writeBackup(
	ctx context.Context, restore *backup.Restore, builder *schema.Builder, set schemastore.Set, result *BackupRestore,
) (err error) {
	if err := backup.Prepare(ctx, restore.Client); err != nil {
		return err
	}

	// The rows of a table can refer to others that are written later. SQLite cannot add the
	// foreign keys to a table with rows, but it can ignore them for a connection.
	withForeignKeys := !a.config.DBConfig.DisableForeignKeys
	later := withForeignKeys && restore.Client.Dialect() != dialect.SQLite
	migrate := func(withoutForeignKeys bool) error {
		client, err := restore.Client.Reload(ctx, builder, nil, withoutForeignKeys)
		if err == nil {
			restore.Client = client
		}
		return err
	}
	if err := migrate(!withForeignKeys || later); err != nil {
		return fmt.Errorf("creating the tables: %w", err)
	}
	if err := restore.Write(ctx); err != nil {
		return err
	}
	if later {
		if err := migrate(false); err != nil {
			return fmt.Errorf("adding the foreign keys: %w", err)
		}
	}

	if result.Webhooks, err = backup.TurnWebhooksOff(ctx, restore.Client); err != nil {
		return err
	}
	if result.Disks, err = a.filesOfBackup(ctx, restore.Client); err != nil {
		return err
	}
	if a.config.SchemaConfig.InDatabase() {
		err = schemastore.StoreRestored(ctx, restore.Client, set, schemastore.Options{
			AppVersion: Version, SystemChecksum: schemastore.SystemChecksum(a.SystemSchemas()...),
		})
	} else {
		result.SchemasDir = a.schemasDir
		_, _, err = set.WriteDir(a.schemasDir, nil)
	}
	if err != nil {
		return err
	}

	return markRestore(ctx, restore.Client, false)
}

// schemasOfBackup checks the schemas of a backup, which can have been made by anyone.
func (a *App) schemasOfBackup(info *backup.Info) (schemastore.Set, *schema.Builder, error) {
	set, err := schemastore.NewSet(info.Schemas)
	if err != nil {
		return nil, nil, fmt.Errorf("the schemas of the backup: %w", err)
	}
	builder, err := set.Builder(a.SystemSchemas()...)
	if err != nil {
		return nil, nil, fmt.Errorf("the schemas of the backup: %w", err)
	}
	if err := hiddenschema.CheckSchemas(builder); err != nil {
		return nil, nil, fmt.Errorf("the schemas of the backup: %w", err)
	}
	if a.config.SchemaConfig.InDatabase() {
		return set, builder, nil
	}

	if err := os.MkdirAll(a.schemasDir, 0755); err != nil {
		return nil, nil, err
	}
	files, err := schemastore.ReadDir(a.schemasDir)
	if err != nil {
		return nil, nil, err
	}
	difference := files.Difference(set)
	if others := slices.Concat(difference.Changed, difference.Removed); len(others) > 0 {
		return nil, nil, fmt.Errorf("%s has other schema files than the backup: %s. Move them to another directory first",
			a.schemasDir, strings.Join(others, ", "))
	}

	return set, builder, nil
}

// connectForRestore returns a client that writes no migration files: those of the old app
// belong to its database. It has only one connection, whose settings count until the end.
func (a *App) connectForRestore(builder *schema.Builder) (db.Client, error) {
	config := a.config.DBConfig.Clone()
	config.WithoutMigrationFiles = true
	config.MaxOpenConns, config.MaxIdleConns, config.ConnMaxIdleTime, config.ConnMaxLifetime = 1, 1, -1, 0
	config.Hooks = func() *db.Hooks { return &db.Hooks{} }
	if err := os.MkdirAll(config.MigrationDir, 0755); err != nil {
		return nil, err
	}

	return entdbadapter.Connect(config, builder)
}

func (a *App) filesOfBackup(ctx context.Context, client db.Client) ([]DiskFiles, error) {
	files, err := backup.Files(ctx, client)
	if err != nil {
		return nil, err
	}
	storage := a.config.StorageConfig
	if storage == nil {
		if err := a.readJSONEnv("STORAGE", &storage); err != nil {
			return nil, err
		}
	}
	names := []string{}
	if storage == nil || storage.Disks == nil {
		names = append(names, "public") // the default disk
	} else {
		for _, disk := range storage.Disks {
			names = append(names, disk.Name)
		}
	}

	disks := []DiskFiles{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		disks = append(disks, DiskFiles{Disk: name, Files: files[name], Missing: !slices.Contains(names, name)})
	}

	return disks, nil
}
