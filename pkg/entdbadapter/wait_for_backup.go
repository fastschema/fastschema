package entdbadapter

import (
	"context"
	"errors"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
)

// ErrBackupRunning is the error for a change of the tables during a backup.
var ErrBackupRunning = errors.New("a backup of the database is running. A change of the tables would block " +
	"the app until its end. Try again when it has finished")

// BackupPatience is how long a change of the tables waits for the end of a backup: longer than
// the lease, so that a crash does not prevent a start. Only tests change it.
var BackupPatience = fs.BackupLease + 10*time.Second

var backupInterval = time.Second

func (m *managedObjects) waitForBackup(ctx context.Context) error {
	return waitForBackup(ctx, m.driver, m.config.Logger)
}

// waitForBackup waits a short time for a backup that an instance of the app makes. On
// PostgreSQL and MySQL, a statement that changes a table waits until nobody reads the table,
// and all other statements wait behind it. SQLite has no such queue.
//
// It must run before the first change of a migration.
func waitForBackup(ctx context.Context, driver dialect.Driver, log logger.Logger) error {
	hasTable, ok := hasTableQueries[driver.Dialect()]
	if !ok || driver.Dialect() == dialect.SQLite {
		return nil
	}
	count := func(query string, args []any) (int, error) {
		rows := &sql.Rows{}
		if err := driver.Query(ctx, query, args, rows); err != nil {
			return 0, err
		}
		defer rows.Close()

		return sql.ScanInt(rows)
	}
	if tables, err := count(hasTable, []any{fs.BackupTable}); err != nil || tables == 0 {
		return err
	}

	query, args := sql.Dialect(driver.Dialect()).Select().Count().From(sql.Table(fs.BackupTable)).Where(sql.And(
		sql.EQ("state", fs.BackupRunning), sql.ExprP("lease_until >= "+CurrentTimeSQL[driver.Dialect()]),
	)).Query()
	for deadline, waiting := time.Now().Add(BackupPatience), false; ; waiting = true {
		if driver.Dialect() == dialect.MySQL {
			// In a transaction, MySQL would always return the first answer. The first change
			// of a table ends the transaction in any case.
			if err := driver.Exec(ctx, "COMMIT", []any{}, nil); err != nil {
				return err
			}
		}
		running, err := count(query, args)
		if err != nil || running == 0 {
			return err
		}
		if time.Now().After(deadline) {
			return ErrBackupRunning
		}
		if !waiting && log != nil {
			log.Infof("migration: waiting for the end of a backup of the database, for %s at most", BackupPatience)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backupInterval):
		}
	}
}
