package entdbadapter

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	atlasSchema "ariga.io/atlas/sql/schema"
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
	if err := d.useStoredNames(); err != nil {
		return err
	}
	migrationDir, err := atlasMigrate.NewLocalDir(d.migrationDir)
	if err != nil {
		return err
	}

	driver, conn, err := d.migrationDriver(ctx)
	if err != nil {
		return err
	}
	defer conn.release(ctx)

	atlasDriver, err := getAtlasMigrateDriver(driver.Dialect(), conn)
	if err != nil {
		return err
	}

	managed := loadManagedObjects(ctx, d.config, driver, atlasDriver, disableForeignKeys)
	managed.hasVersions = func(table string) bool {
		return tableHasVersions(driver.Dialect(), d.schemaBuilder.Schemas(), table)
	}
	tables := append(slices.Clone(d.tables), appendEntTables...)
	junctions := func(changes *db.Changes) ([]atlasSchema.Change, []string, error) {
		return d.planJunctions(ctx, managed, changes)
	}
	applied := &atlasMigrate.Plan{Name: AutoMigrationName}
	if err := managed.renameAndCreate(ctx, changes, tables, junctions, func(renames []*atlasMigrate.Change) error {
		applied.Changes = append(applied.Changes, renames...)
		triggers, err := loadTriggers(ctx, driver.Dialect(), conn)
		if err != nil {
			return err
		}
		migrate, err := d.newEntMigrate(
			driver,
			migrationDir,
			entSchema.WithForeignKeys(!disableForeignKeys),
			entSchema.WithDiffHook(managed.diff(ctx)),
			entSchema.WithApplyHook(func(next entSchema.Applier) entSchema.Applier {
				return entSchema.ApplyFunc(func(ctx context.Context, conn entDialect.ExecQuerier, plan *atlasMigrate.Plan) error {
					triggers.keep(plan)
					if err := managed.waitForBackup(ctx); err != nil {
						return err
					}
					applied.Changes = append(applied.Changes, plan.Changes...)
					return next.Apply(ctx, conn, plan)
				})
			}),
		)
		if err != nil {
			return err
		}
		return migrate.Create(ctx, tables...)
	}); err != nil {
		return err
	}
	managed.save(ctx, true)
	d.created = managed.created

	if len(applied.Changes) == 0 || d.config.WithoutMigrationFiles {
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

// renameAndCreate does the renames, and then what the create function does. If that fails, the
// renames are undone, here or by the next migration.
func (m *managedObjects) renameAndCreate(
	ctx context.Context,
	changes *db.Changes,
	tables []*entSchema.Table,
	junctions func(changes *db.Changes) ([]atlasSchema.Change, []string, error),
	create func(renames []*atlasMigrate.Change) error,
) error {
	if m.driver.Dialect() == entDialect.Postgres {
		changes = storedNames(changes)
	}
	log := changes.Renames
	renamed, unclear, err := m.finishEarlier(ctx, changes, tables)
	if err != nil {
		return err
	}
	if renamed {
		// The junction tables have other names too.
		rest := *changes
		rest.RemovedJunctions = nil
		changes = &rest
	}
	first, oldJunctions, err := junctions(changes)
	if err != nil {
		return err
	}
	changes = orderRenames(changes)

	items, plan := changes.Earlier.Planned, &atlasMigrate.Plan{}
	var moves *versionMoves
	if renamed && len(first) > 0 {
		return fmt.Errorf("the names of the removed relations are used again: %s", strings.Join(oldJunctions, ", "))
	}
	if !renamed {
		planned, err := renameChanges(ctx, m, changes, first...)
		if err != nil {
			return err
		}
		if items = renamesOf(planned); len(planned) > 0 {
			if plan, err = planChanges(ctx, m.atlas, planned); err != nil {
				return err
			}
			if err := m.waitForBackup(ctx); err != nil {
				return err
			}
			if moves, err = m.versionMoves(ctx, items); err != nil {
				return err
			}
			moves.add(plan)
			if log != nil {
				if err := log.Before(db.RenameState{Planned: slices.Concat(unclear, items)}); err != nil {
					return err
				}
			}
			if left, err := applyPlan(ctx, m.driver, plan); err != nil {
				switch {
				case log == nil && left:
					m.warnLeft(items, moves)
				case log != nil && !left:
					return errors.Join(err, log.After(db.RenameState{Planned: unclear}))
				}
				return err
			}
		}
	}
	for _, item := range items {
		if item.Type == "table" && !slices.ContainsFunc(changes.RenameTables, func(c *db.RenameItem) bool { return c.From == item.From }) {
			oldJunctions = append(oldJunctions, item.From)
		}
	}
	m.forget(oldJunctions)
	m.setAsideColumns(changes, items)
	m.rename(changes, renamed)
	if log != nil && len(items) > 0 && len(unclear) == 0 {
		if err := log.After(db.RenameState{Planned: items, Renamed: true}); err != nil {
			return err
		}
	}

	if err := create(plan.Changes); err != nil {
		if log == nil && len(plan.Changes) > 0 {
			if e := revertPlan(ctx, m.driver, plan); e != nil {
				m.warnLeft(items, moves)
				err = errors.Join(err, e)
			}
		}
		return &CreateError{Names: m.created, Err: err}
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
	if err := d.useStoredNames(); err != nil {
		return err
	}
	driver, conn, err := d.migrationDriver(ctx)
	if err != nil {
		return err
	}
	defer conn.release(ctx)

	atlasDriver, err := getAtlasMigrateDriver(driver.Dialect(), conn)
	if err != nil {
		return err
	}

	managed := loadManagedObjects(ctx, d.config, driver, atlasDriver, d.config.DisableForeignKeys)
	oldJunctions, oldJunctionNames, err := d.planJunctions(ctx, managed, &db.Changes{})
	if err != nil {
		return err
	}
	if len(oldJunctions) > 0 {
		if formatter.first, err = planChanges(ctx, atlasDriver, oldJunctions); err != nil {
			return err
		}
	}
	managed.forget(oldJunctionNames)
	managed.ignored = oldJunctionNames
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
