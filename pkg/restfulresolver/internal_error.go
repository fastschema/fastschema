package restfulresolver

import (
	"net/http"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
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

// setErrorResult logs internal errors, and sets the status and the public error of
// a failed request.
func (c *Context) setErrorResult(result *fs.Result) *fs.Result {
	c.result = result
	if result.Error.Status >= http.StatusInternalServerError {
		c.Logger().Error(result.Error.Error())
		if isDatabaseError(result.Error) {
			c.result = &fs.Result{Error: errors.InternalServerError()}
		}
	}

	if result.Error.Status != 0 {
		c.Status(result.Error.Status)
	}

	return c.result
}
