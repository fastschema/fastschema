package entdbadapter

import (
	"context"
	"database/sql"

	"entgo.io/ent/dialect"
	dialectSql "entgo.io/ent/dialect/sql"
)

// connDriver is a driver that uses a single connection.
type connDriver struct {
	dialectSql.Conn

	conn    *sql.Conn
	dialect string
}

func (d *connDriver) Dialect() string { return d.dialect }

func (d *connDriver) Close() error { return d.conn.Close() }

func (d *connDriver) Tx(ctx context.Context) (dialect.Tx, error) {
	tx, err := d.conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}

	return &dialectSql.Tx{Conn: dialectSql.Conn{ExecQuerier: tx}, Tx: tx}, nil
}

// migrationDriver returns a driver for a migration. Its connection returns to
// the pool when the driver is closed.
//
// A migration needs a connection of its own: for SQLite, ent turns the foreign
// keys off for a connection and then begins a transaction. With a pool, that can
// be another connection, on which replacing a table deletes the rows that refer
// to it.
func (d *Adapter) migrationDriver(ctx context.Context) (dialect.Driver, *sql.Conn, error) {
	sqldb := d.sqldb
	driver := d.driver
	if debug, ok := driver.(*dialect.DebugDriver); ok {
		driver = debug.Driver
	}
	if entDriver, ok := driver.(*dialectSql.Driver); ok {
		sqldb = entDriver.DB()
	}

	conn, err := sqldb.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}

	driver = &connDriver{Conn: dialectSql.Conn{ExecQuerier: conn}, conn: conn, dialect: d.driver.Dialect()}
	if d.config.LogQueries {
		driver = dialect.DebugWithContext(driver, CreateDebugFN(d.config))
	}

	return driver, conn, nil
}
