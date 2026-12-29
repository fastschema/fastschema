package entdbadapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	entDialect "entgo.io/ent/dialect"
	entSchema "entgo.io/ent/dialect/sql/schema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
)

// Migrate changes the database to the schemas of the adapter. Tables and columns
// are renamed first, so that they are compared with the schemas by their new
// name. If the other changes fail, they get the old name back.
func (d *Adapter) Migrate(
	ctx context.Context,
	changes *db.Changes,
	disableForeignKeys bool,
	appendEntTables ...*entSchema.Table,
) (err error) {
	changes = utils.If(changes == nil, &db.Changes{}, changes)
	migrationDir, err := atlasMigrate.NewLocalDir(d.migrationDir)
	if err != nil {
		return err
	}

	driver, conn, err := d.migrationDriver(ctx)
	if err != nil {
		return err
	}
	defer releaseMigrationConn(ctx, driver.Dialect(), conn)

	atlasDriver, err := getAtlasMigrateDriver(driver.Dialect(), conn)
	if err != nil {
		return err
	}

	managed := loadManagedObjects(ctx, d.config, driver, atlasDriver, disableForeignKeys)
	if err := undoRenames(ctx, driver, managed, changes); err != nil {
		return err
	}
	oldJunctions, oldJunctionNames, err := d.planJunctions(ctx, managed, changes)
	if err != nil {
		return err
	}
	planned, err := renameChanges(ctx, atlasDriver, changes, oldJunctions...)
	if err != nil {
		return err
	}
	var renames *atlasMigrate.Plan
	items := renamesOf(planned)
	if len(planned) > 0 {
		if renames, err = planChanges(ctx, atlasDriver, planned); err != nil {
			return err
		}
		if changes.Renames != nil {
			if err := changes.Renames.Planned(items); err != nil {
				return err
			}
		}
	}

	if renames, err = d.moveVersions(ctx, driver, renames, changes); err != nil {
		return err
	}

	applied := &atlasMigrate.Plan{Name: AutoMigrationName}
	if renames != nil {
		if err := applyPlan(ctx, driver, renames); err != nil {
			return managed.failed(changes, items, err)
		}
		applied.Changes = append(applied.Changes, renames.Changes...)
	}
	managed.forget(oldJunctionNames)
	managed.rename(changes)

	var migrate *entSchema.Atlas
	var triggers sqliteTriggers
	if changes.Renames != nil && len(changes.Undo) == 0 {
		err = changes.Renames.Done()
	}
	if err == nil {
		triggers, err = loadTriggers(ctx, driver.Dialect(), conn)
	}
	if err == nil {
		migrate, err = d.newEntMigrate(
			driver,
			migrationDir,
			entSchema.WithForeignKeys(!disableForeignKeys),
			entSchema.WithDiffHook(managed.diff(ctx)),
			entSchema.WithApplyHook(func(next entSchema.Applier) entSchema.Applier {
				return entSchema.ApplyFunc(func(ctx context.Context, conn entDialect.ExecQuerier, plan *atlasMigrate.Plan) error {
					triggers.keep(plan)
					applied.Changes = append(applied.Changes, plan.Changes...)
					return next.Apply(ctx, conn, plan)
				})
			}),
		)
	}

	if err == nil {
		err = migrate.Create(ctx, append(d.tables, appendEntTables...)...)
	}
	if err != nil {
		if renames != nil {
			err = managed.failed(changes, items, errors.Join(err, revertPlan(ctx, driver, renames)))
		}
		return &CreateError{Names: managed.created, Err: err}
	}
	managed.save(ctx, true)
	d.created = managed.created

	if len(applied.Changes) == 0 {
		return nil
	}

	formatter := &migrationFormatter{dir: d.migrationDir}
	if err := atlasMigrate.NewPlanner(nil, migrationDir,
		atlasMigrate.PlanFormat(formatter),
		atlasMigrate.PlanWithChecksum(false),
	).WritePlan(applied); err != nil {
		return fmt.Errorf("writing migration plan: %w", err)
	}

	if err := d.recordMigration(ctx, driver, formatter.version); err != nil {
		managed.warnf("cannot mark %s_%s as applied: %v", formatter.version, AutoMigrationName, err)
	}

	return nil
}

// CreateError is the error of a migration that has failed after its renames.
type CreateError struct {
	Names []string // of what it would have created, see Adapter.Created
	Err   error
}

func (e *CreateError) Error() string { return e.Err.Error() }

func (e *CreateError) Unwrap() error { return e.Err }

// newEntMigrate creates a new ent migrate instance with common options
func (d *Adapter) newEntMigrate(
	driver entDialect.Driver,
	dir atlasMigrate.Dir,
	opts ...entSchema.MigrateOption,
) (*entSchema.Atlas, error) {
	migrateOptions := []entSchema.MigrateOption{
		entSchema.WithDir(dir),
		entSchema.WithMigrationMode(entSchema.ModeInspect),
		entSchema.WithDialect(driver.Dialect()),
		entSchema.WithFormatter(&migrationFormatter{dir: d.migrationDir}),
		entSchema.WithDropIndex(true),
		entSchema.WithForeignKeys(true),
	}
	migrateOptions = append(migrateOptions, opts...)

	return entSchema.NewMigrate(driver, migrateOptions...)
}

// GenerateMigrationFiles compares current database state with schema and generates migration SQL.
// This method uses ent's Atlas integration to generate migration files in the migration directory.
func (d *Adapter) GenerateMigrationFiles(ctx context.Context, name string) error {
	if name == "" {
		name = AutoMigrationName
	}

	// Create a local migration directory
	migrationDir, err := atlasMigrate.NewLocalDir(d.migrationDir)
	if err != nil {
		return fmt.Errorf("failed to create migration dir: %w", err)
	}

	return d.diff(ctx, name, migrationDir, &migrationFormatter{dir: d.migrationDir})
}

// diff formats the changes that the database needs for the schemas, and writes the
// files to the directory. It does not apply them.
func (d *Adapter) diff(
	ctx context.Context,
	name string,
	migrationDir atlasMigrate.Dir,
	formatter *migrationFormatter,
) error {
	driver, conn, err := d.migrationDriver(ctx)
	if err != nil {
		return err
	}
	defer releaseMigrationConn(ctx, driver.Dialect(), conn)

	atlasDriver, err := getAtlasMigrateDriver(driver.Dialect(), conn)
	if err != nil {
		return err
	}

	managed := loadManagedObjects(ctx, d.config, driver, atlasDriver, d.config.DisableForeignKeys)
	oldJunctions, oldJunctionNames, err := d.planJunctions(ctx, managed, &db.Changes{})
	if err != nil {
		return err
	}
	renames, err := planRenames(ctx, atlasDriver, &db.Changes{}, oldJunctions...)
	if err != nil {
		return err
	}
	managed.forget(oldJunctionNames)
	managed.ignored = oldJunctionNames
	formatter.first = renames
	formatter.triggers, err = loadTriggers(ctx, driver.Dialect(), conn)
	if err != nil {
		return err
	}
	migrate, err := d.newEntMigrate(
		driver,
		migrationDir,
		entSchema.WithForeignKeys(!d.config.DisableForeignKeys),
		entSchema.WithDiffHook(managed.diff(ctx)),
		entSchema.WithFormatter(formatter),
	)
	if err != nil {
		return fmt.Errorf("failed to create migrate: %w", err)
	}

	// NamedDiff refuses files that are not in the checksum file, like those of
	// automatic migrations and those written by hand.
	checksum, err := migrationDir.Checksum()
	if err != nil {
		return fmt.Errorf("failed to read migration dir: %w", err)
	}
	if err := atlasMigrate.WriteSumFile(migrationDir, checksum); err != nil {
		return fmt.Errorf("failed to write checksum: %w", err)
	}

	// Use NamedDiff to generate migration files without applying them
	// ErrNoPlan means no changes detected
	if err = migrate.NamedDiff(ctx, name, d.tables...); err != nil && !strings.Contains(err.Error(), "no plan") {
		return fmt.Errorf("failed to generate diff: %w", err)
	}

	if !formatter.planOnly {
		managed.save(ctx, false)
	}

	return nil
}
