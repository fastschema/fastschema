// Package missingtable answers requests that need a table which does not exist yet. With
// manual migrations, that is so until somebody creates the tables of a new version.
package missingtable

import (
	"context"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/errors"
)

// Is reports whether one of the tables does not exist. If the database does not say so
// within some seconds, the answer is false. The client must not be a transaction: a failed
// statement can have ended it.
func Is(ctx context.Context, client db.Client, tables ...string) bool {
	inspector, ok := client.(interface {
		HasTable(ctx context.Context, name string) (bool, error)
	})
	if !ok {
		return false
	}

	for _, table := range tables {
		exists, err := inspector.HasTable(ctx, table)
		if err != nil {
			return false // The next question would take as long.
		}
		if !exists {
			return true
		}
	}

	return false
}

// Error returns the answer for an error of the database. If one of the tables does not
// exist, it has the message, which tells what to do. The client is the one of Is.
func Error(ctx context.Context, client db.Client, err error, message string, tables ...string) error {
	if Is(ctx, client, tables...) {
		return errors.ServiceUnavailable(message)
	}

	return errors.InternalServerError().Wrap(err)
}
