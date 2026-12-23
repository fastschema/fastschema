package entdbadapter

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	atlasSchema "ariga.io/atlas/sql/schema"
	"ariga.io/atlas/sql/sqltool"
	"entgo.io/ent/dialect"
	dialectSql "entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/google/uuid"
)

// AutoMigrationName is the name of the files that Migrate writes. The database
// already has their changes, they are for other databases.
const AutoMigrationName = "changes"

const migrationVersionLayout = "20060102150405"

var migrationFileVersion = regexp.MustCompile(`^(\d{14})_`)

var (
	lastMigrationVersion   time.Time
	lastMigrationVersionMu sync.Mutex
)

// NextMigrationVersion returns the current time, or a later one if the process
// has used it or the directory has a file that is not older. The directory is
// optional.
func NextMigrationVersion(dir string) string {
	lastMigrationVersionMu.Lock()
	defer lastMigrationVersionMu.Unlock()

	version := time.Now().UTC().Truncate(time.Second)
	if !version.After(lastMigrationVersion) {
		version = lastMigrationVersion.Add(time.Second)
	}

	var files []string
	if dir != "" {
		files, _ = filepath.Glob(filepath.Join(dir, "*.sql")) // The pattern is valid.
	}
	for _, file := range files {
		matches := migrationFileVersion.FindStringSubmatch(filepath.Base(file))
		if matches == nil {
			continue
		}
		if existing, err := time.Parse(migrationVersionLayout, matches[1]); err == nil && !existing.Before(version) {
			version = existing.Add(time.Second)
		}
	}

	lastMigrationVersion = version
	return version.Format(migrationVersionLayout)
}

// migrationFormatter formats the files of a plan with their own version.
type migrationFormatter struct {
	dir      string
	triggers sqliteTriggers
	first    *atlasMigrate.Plan // applied before the plan, can be nil
	version  string             // of the last plan
	planned  *atlasMigrate.Plan // set by Format
	planOnly bool               // return no files
}

func (f *migrationFormatter) Format(plan *atlasMigrate.Plan) ([]atlasMigrate.File, error) {
	f.triggers.keep(plan)
	if f.first != nil {
		plan.Changes = slices.Concat(f.first.Changes, plan.Changes)
	}
	f.planned = plan
	if f.planOnly {
		return nil, nil
	}

	files, err := sqltool.GolangMigrateFormatter.Format(plan)
	if err != nil {
		return nil, err
	}

	f.version = NextMigrationVersion(f.dir)
	for i, file := range files {
		files[i] = atlasMigrate.NewLocalFile(
			migrationFileVersion.ReplaceAllString(file.Name(), f.version+"_"),
			file.Bytes(),
		)
	}

	return files, nil
}

// recordMigration marks the file of an automatic migration as applied. Otherwise
// it would be pending, but it cannot be applied to this database again.
func (d *Adapter) recordMigration(ctx context.Context, driver dialect.Driver, version string) error {
	migrations, err := d.schemaBuilder.Schema("migration")
	if err != nil {
		return nil //nolint:nilerr // The application does not have the system schemas.
	}

	query, args := dialectSql.Dialect(driver.Dialect()).
		Insert(migrations.Namespace).
		Columns("id", "version", "name", "applied_at").
		Values(uuid.NewString(), version, AutoMigrationName, time.Now().UTC().Truncate(time.Second)).
		Query()

	return driver.Exec(ctx, query, args, nil)
}

// HasTable tells a missing table from one that cannot be read.
func (d *Adapter) HasTable(ctx context.Context, name string) (bool, error) {
	atlasDriver, err := getAtlasMigrateDriver(d.Dialect(), d.DB())
	if err != nil {
		return false, err
	}

	current, err := atlasDriver.InspectSchema(ctx, "", &atlasSchema.InspectOptions{
		Mode:   atlasSchema.InspectTables,
		Tables: []string{name},
	})
	if err != nil {
		return false, fmt.Errorf("looking for the table %s: %w", name, err)
	}

	_, exists := current.Table(name)
	return exists, nil
}

// WithMigrationTx runs fn in a transaction for migration files.
//
// The files that replace an SQLite table need disableForeignKeys, because the
// rows that refer to the table would be deleted. SQLite ignores the statement
// for it in a transaction.
func (d *Adapter) WithMigrationTx(
	ctx context.Context,
	disableForeignKeys bool,
	fn func(tx db.Client) error,
) (err error) {
	driver, conn, err := d.migrationDriver(ctx)
	if err != nil {
		return err
	}
	defer releaseMigrationConn(ctx, driver.Dialect(), conn)

	if disableForeignKeys && driver.Dialect() == dialect.SQLite {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = off"); err != nil {
			return err
		}
		defer func() {
			if _, e := conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA foreign_keys = on"); e != nil {
				err = errors.Join(err, fmt.Errorf("enabling the foreign keys: %w", e))
			}
		}()
	}

	dialectTx, err := driver.Tx(ctx)
	if err != nil {
		return err
	}
	tx := &Tx{
		ctx:    ctx,
		driver: &TxDriver{driver: driver, dialectTx: dialectTx},
		client: d,
		config: d.config,
	}

	finished := false
	defer func() {
		if !finished { // fn panicked
			_ = tx.Rollback()
		}
	}()
	err = fn(tx)
	finished = true
	if err != nil {
		return errors.Join(err, tx.Rollback())
	}

	// PostgreSQL connections may have prepared statements for the old tables.
	defer d.schemaVersion.Add(1)

	return tx.Commit()
}
