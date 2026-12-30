package restfulresolver

import (
	"cmp"
	"io/fs"
	"net/http"
	"os"
	"strings"

	"entgo.io/ent/dialect/sql/sqlgraph"
	appfs "github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/writeconflict"
	"github.com/go-sql-driver/mysql"
)

// isDatabaseError reports whether an error comes from the driver of a database.
// Its message contains parts of the statement and of the database structure.
func isDatabaseError(err error) bool {
	var (
		mysqlErr    *mysql.MySQLError
		postgresErr interface{ SQLState() string }
		sqliteErr   interface{ SQL() string }
	)

	return errors.As(err, &mysqlErr) || errors.As(err, &postgresErr) || errors.As(err, &sqliteErr)
}

// isFileError reports whether an error contains a path of the server.
func isFileError(err error) bool {
	var (
		pathErr *fs.PathError
		linkErr *os.LinkError
	)

	return errors.As(err, &pathErr) || errors.As(err, &linkErr)
}

// publicError returns the error for the client. Clients get the messages of the
// app, but not those of the database drivers and the operating system, and no places
// in the code of a plugin.
func publicError(err *errors.Error) *errors.Error {
	if !isDatabaseError(err) && !isFileError(err) {
		message, detail := withoutScriptPlaces(err.Message), withoutScriptPlaces(err.Detail)
		if message == err.Message && detail == err.Detail {
			return err
		}
		if message == "" {
			message = http.StatusText(cmp.Or(err.Status, http.StatusInternalServerError))
		}

		return &errors.Error{Status: err.Status, Code: err.Code, Message: message, Detail: detail, Data: err.Data}
	}

	public := &errors.Error{Status: err.Status, Code: err.Code}
	if err.Status < http.StatusInternalServerError {
		public.Message = clientErrorMessage(err)
	}

	return public
}

// publicMessage is publicError for clients that only get a text.
func publicMessage(err error) string {
	if !isDatabaseError(err) && !isFileError(err) && withoutScriptPlaces(err.Error()) == err.Error() {
		return err.Error()
	}

	return publicError(errors.From(err)).Error()
}

// clientErrorMessage describes why the database refused the data of a request.
func clientErrorMessage(err error) string {
	switch message := err.Error(); {
	case writeconflict.Is(err):
		return writeconflict.Message
	case sqlgraph.IsUniqueConstraintError(err):
		return "A record with the same value already exists"
	case sqlgraph.IsForeignKeyConstraintError(err):
		return "The request refers to a record that does not exist, or other records refer to this record"
	case strings.Contains(message, "NOT NULL constraint failed"), // SQLite
		strings.Contains(message, "violates not-null constraint"), // PostgreSQL
		strings.Contains(message, "Error 1048"),                   // MySQL
		strings.Contains(message, "Error 1364"):                   // MySQL
		return "A required field has no value"
	default:
		return "The database does not accept the request"
	}
}

// setErrorResult logs internal errors, and sets the status and the public error of
// a failed request.
func (c *Context) setErrorResult(result *appfs.Result) *appfs.Result {
	public := publicError(result.Error)
	if result.Error.Status >= http.StatusInternalServerError {
		c.Logger().Error(result.Error.Error())
	} else if public != result.Error {
		c.Logger().Warn(result.Error.Error())
	}

	c.result = result
	if public != result.Error {
		c.result = &appfs.Result{Error: public}
	}

	if public.Status != 0 {
		c.Status(public.Status)
	}

	return c.result
}
