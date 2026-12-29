package entdbadapter

import (
	"errors"
	"fmt"
	"strings"

	"github.com/ncruces/go-sqlite3"
)

// onlyMainFile is called for each new connection, before anything can use it. ATTACH and
// VACUUM, which attaches a file too, then fail in SQLite. SQL can not change a limit.
func onlyMainFile(connection *sqlite3.Conn) error {
	connection.Limit(sqlite3.LIMIT_ATTACHED, 0)
	if limit := connection.Limit(sqlite3.LIMIT_ATTACHED, -1); limit != 0 {
		return errors.New("the limit of attached databases of SQLite can not be set")
	}

	return nil
}

// statementError explains the error of a statement that needs another file.
func statementError(err error) error {
	if !strings.Contains(err.Error(), "too many attached databases - max 0") {
		return err
	}

	return fmt.Errorf("ATTACH and VACUUM are not permitted, "+
		"because the files of plugins are restricted (APP_PLUGIN_RESTRICT_FILES): %w", err)
}
