package entdbadapter

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

const connSchemaVersion = "fastschema.schema_version"

// openPgx opens a pool that replaces the connections from before the last change
// of schemaVersion. PostgreSQL connections keep prepared statements, which fail
// when a migration changed the columns of their result.
func openPgx(dsn string, schemaVersion *atomic.Int64) (*sql.DB, error) {
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}

	return stdlib.OpenDB(
		*config,
		stdlib.OptionAfterConnect(func(_ context.Context, conn *pgx.Conn) error {
			conn.PgConn().CustomData()[connSchemaVersion] = schemaVersion.Load()
			return nil
		}),
		stdlib.OptionResetSession(func(_ context.Context, conn *pgx.Conn) error {
			if conn.PgConn().CustomData()[connSchemaVersion] != schemaVersion.Load() {
				return driver.ErrBadConn
			}
			return nil
		}),
	), nil
}
