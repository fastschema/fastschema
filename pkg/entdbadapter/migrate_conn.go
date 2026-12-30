package entdbadapter

import (
	"context"
	"database/sql"
	"errors"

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
	return beginTx(ctx, func(ctx context.Context) (dialect.Tx, error) {
		tx, err := d.conn.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}

		return &dialectSql.Tx{Conn: dialectSql.Conn{ExecQuerier: tx}, Tx: tx}, nil
	})
}

// migrationTx is rolled back before Commit returns if its context has ended. By itself,
// database/sql does that later. Until then, the next statements on the connection would be
// part of this transaction, and their COMMIT would commit it.
type migrationTx struct {
	dialect.Tx

	ctx context.Context
}

func beginTx(ctx context.Context, begin func(ctx context.Context) (dialect.Tx, error)) (dialect.Tx, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tx, err := begin(context.WithoutCancel(ctx))
	if err != nil {
		return nil, err
	}

	return &migrationTx{Tx: tx, ctx: ctx}, nil
}

func (tx *migrationTx) Commit() error {
	if err := tx.ctx.Err(); err != nil {
		return errors.Join(err, tx.Rollback())
	}

	return tx.Tx.Commit()
}

// migrationConn is the connection of a migration.
type migrationConn struct {
	*sql.Conn

	sqlite      bool
	foreignKeys bool // SQLite checked them before the migration
}

// release returns the connection to the pool. A plan that failed may have left the setting of
// sqliteTriggers.keep, and ent cannot turn the foreign keys on again if the context has ended.
func (c *migrationConn) release(ctx context.Context) {
	ctx = context.WithoutCancel(ctx)
	if c.sqlite {
		_, _ = c.ExecContext(ctx, "PRAGMA legacy_alter_table = off")
	}
	if c.foreignKeys {
		_, _ = c.ExecContext(ctx, "PRAGMA foreign_keys = on")
	}
	_ = c.Close()
}

// migrationDriver returns a driver for a migration, and its connection, which has to be
// released at the end.
//
// A migration needs a connection of its own: for SQLite, ent turns the foreign
// keys off for a connection and then begins a transaction. With a pool, that can
// be another connection, on which replacing a table deletes the rows that refer
// to it.
func (d *Adapter) migrationDriver(ctx context.Context) (dialect.Driver, *migrationConn, error) {
	sqldb := d.sqldb
	driver := d.driver
	if debug, ok := driver.(*dialect.DebugDriver); ok {
		driver = debug.Driver
	}
	if entDriver, ok := driver.(*dialectSql.Driver); ok {
		sqldb = entDriver.DB()
	}

	sqlConn, err := sqldb.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	conn := &migrationConn{Conn: sqlConn, sqlite: d.driver.Dialect() == dialect.SQLite}
	if conn.sqlite {
		if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&conn.foreignKeys); err != nil {
			return nil, nil, errors.Join(err, conn.Close())
		}
	}

	driver = &connDriver{Conn: dialectSql.Conn{ExecQuerier: conn}, conn: sqlConn, dialect: d.driver.Dialect()}
	if d.config.LogQueries {
		driver = dialect.DebugWithContext(driver, CreateDebugFN(d.config))
	}

	return driver, conn, nil
}
