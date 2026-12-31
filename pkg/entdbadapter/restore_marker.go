package entdbadapter

import (
	"context"
	"errors"
)

// RestoreTable exists while a backup is restored. If the restore ends with an error or is
// stopped, the table stays, so that nobody takes a part of the data for all of it.
const RestoreTable = "_restore_incomplete"

// ErrIncompleteRestore is the error for a database with the RestoreTable.
var ErrIncompleteRestore = errors.New("the database has only a part of a backup, because a restore did not finish " +
	"or still runs (it has the table " + RestoreTable + "). Use a new, empty database and restore the backup again")

// checkRestore refuses a database with a part of a backup. Whether the database can be used
// at all is up to the next statement, so other errors do not count.
func (d *Adapter) checkRestore() error {
	if _, ok := hasTableQueries[d.Dialect()]; !ok || d.config.Driver == "sqlmock" {
		return nil
	}
	if incomplete, err := d.HasTable(context.Background(), RestoreTable); err != nil || !incomplete {
		return nil //nolint:nilerr // see above
	}

	return ErrIncompleteRestore
}

// MarkRestore creates or removes the RestoreTable.
func (d *Adapter) MarkRestore(ctx context.Context, running bool) error {
	statement := "DROP TABLE " + RestoreTable
	if running {
		// PostgreSQL and MySQL accept only one of two restores that begin together.
		statement = "CREATE TABLE " + RestoreTable + " (started varchar(1))"
	}
	_, err := d.DB().ExecContext(ctx, statement)

	return err
}
