// Package missingtable answers requests that need a table which does not exist yet. With
// manual migrations, that is so until somebody creates the tables of a new version.
package missingtable

import (
	"context"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/errors"
)

// Error returns the answer for an error of the database. If one of the tables does not
// exist, it has the message, which tells what to do. The client must not be a
// transaction: a failed statement can have ended it.
func Error(ctx context.Context, client db.Client, err error, message string, tables ...string) error {
	if inspector, ok := client.(interface {
		HasTable(ctx context.Context, name string) (bool, error)
	}); ok {
		for _, table := range tables {
			if exists, checkErr := inspector.HasTable(ctx, table); checkErr == nil && !exists {
				return errors.ServiceUnavailable(message)
			}
		}
	}

	return errors.InternalServerError().Wrap(err)
}
