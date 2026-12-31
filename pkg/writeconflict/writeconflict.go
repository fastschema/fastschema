// Package writeconflict finds errors of a database that only tell that another transaction has
// changed or locked the same rows. The same request can work a moment later.
package writeconflict

import (
	"slices"

	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/go-sql-driver/mysql"
)

// Message is the answer for the client.
const Message = "Another request has changed the records at the same time. Nothing is saved, try it again"

var (
	mysqlCodes = []uint16{
		1020, // MariaDB: the record has changed since the snapshot of the transaction
		1205, // lock wait timeout
		1213, // deadlock
	}
	postgresCodes = []string{
		"40001", // serialization failure
		"40P01", // deadlock
	}
)

// Is reports whether the error or one that it wraps is a conflict. It looks at all of them: MySQL
// ends the transaction, so the rollback to a savepoint has an error of its own.
func Is(err error) bool {
	switch e := err.(type) { //nolint:errorlint // it unwraps the errors itself, also those with several
	case nil:
		return false
	case *mysql.MySQLError:
		return slices.Contains(mysqlCodes, e.Number)
	case interface{ SQLState() string }:
		return slices.Contains(postgresCodes, e.SQLState())
	case interface{ Unwrap() []error }:
		return slices.ContainsFunc(e.Unwrap(), Is)
	case interface{ Unwrap() error }:
		return Is(e.Unwrap())
	}

	return false
}

// Error gives a conflict the status 409. It returns other errors, and those that have a status
// already, as they are.
func Error(err error) error {
	var status *errors.Error
	if !Is(err) || errors.As(err, &status) && status.Status != 0 {
		return err
	}

	conflict := errors.Conflict(Message)
	wrapped := conflict.Wrap(err)
	if errors.As(wrapped, &status) {
		status.Message = Message
	}

	return wrapped
}
