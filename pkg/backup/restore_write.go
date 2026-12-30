package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	dialectsql "entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/schema"
)

// Write writes the rows. Check must have returned no error, and the tables must exist
// without foreign keys. SQLite cannot add foreign keys later, so they are not checked here.
func (r *Restore) Write(ctx context.Context) (err error) {
	conn, err := r.Client.DB().Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()

	switch r.Client.Dialect() {
	case dialect.SQLite:
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = off"); err != nil {
			return err
		}
		defer func() {
			_, e := conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA foreign_keys = on")
			err = errors.Join(err, e)
		}()
	case dialect.MySQL:
		// MySQL would count for the ID 0, and cut values that are too long.
		if _, err := conn.ExecContext(ctx, "SET SESSION sql_mode = CONCAT(@@sql_mode, ',NO_AUTO_VALUE_ON_ZERO,STRICT_ALL_TABLES')"); err != nil {
			return err
		}
		defer func() {
			_, e := conn.ExecContext(context.WithoutCancel(ctx), "SET SESSION sql_mode = DEFAULT")
			err = errors.Join(err, e)
		}()
	}

	if err := r.writeRows(ctx, conn); err != nil {
		return err
	}
	for _, table := range r.tables {
		if err := table.finish(ctx, conn, r.Client.Dialect()); err != nil {
			return fmt.Errorf("table %s: %w", table.stored.Name, err)
		}
	}
	if r.Client.Dialect() == dialect.SQLite && !r.Client.Config().DisableForeignKeys {
		return checkForeignKeys(ctx, conn)
	}

	return nil
}

func (r *Restore) writeRows(ctx context.Context, conn *sql.Conn) error {
	file, err := r.Open()
	if err != nil {
		return err
	}
	defer file.Close()

	rows := newRowParser()
	batch := &batch{conn: conn, dialect: r.Client.Dialect(), table: -1}
	defer batch.rollback()
	_, manifest, err := read(file, r.Passphrase, visitor{
		info: rows.setInfo,
		row: func(table int, line []byte) error {
			if table != batch.table {
				if err := batch.end(ctx); err != nil {
					return err
				}
				batch.begin(table, r.tables[table])
			}
			if err := rows.parse(table, line); err != nil {
				return err
			}
			values := rows.values[:len(rows.types[table])]
			convert(batch.dialect, rows.types[table], values)
			return batch.add(ctx, values, len(line))
		},
	})
	if err != nil {
		return err
	}
	if err := batch.end(ctx); err != nil {
		return err
	}
	for i, count := range manifest.Tables {
		if r.tables[i].expected != count {
			return errors.New("the file was changed during the restore")
		}
	}

	return nil
}

// convert changes the values to what the app would write. It stores JSON as bytes in SQLite,
// which does not find a text if it is compared with bytes.
func convert(dialectName string, types []schema.FieldType, values []any) {
	for i, value := range values {
		switch v := value.(type) {
		case time.Time:
			values[i] = storedTime(dialectName, v)
		case string:
			if types[i] == schema.TypeJSON && dialectName == dialect.SQLite {
				values[i] = []byte(v)
			}
		}
	}
}

// finish counts the rows and lets the database count the IDs from the highest one.
func (t *target) finish(ctx context.Context, conn *sql.Conn, dialectName string) error {
	var rows int64
	name := dialectsql.Table(t.stored.Name)
	query, _ := dialectsql.Dialect(dialectName).Select().Count().From(name).Query()
	if err := conn.QueryRowContext(ctx, query).Scan(&rows); err != nil {
		return err
	}
	if rows != t.expected.Rows {
		return fmt.Errorf("the table has %d rows instead of %d", rows, t.expected.Rows)
	}
	if t.stored.Sequence == "" || rows == 0 || dialectName != dialect.Postgres {
		return nil // The others look at the highest ID.
	}

	var highest int64
	query, _ = dialectsql.Dialect(dialectName).Select(dialectsql.Max(t.stored.Sequence)).From(name).Query()
	if err := conn.QueryRowContext(ctx, query).Scan(&highest); err != nil || highest < 1 {
		return err
	}
	var sequence sql.NullString
	quoted := `"` + strings.ReplaceAll(t.stored.Name, `"`, `""`) + `"`
	if err := conn.QueryRowContext(ctx, "SELECT pg_get_serial_sequence($1, $2)", quoted, t.stored.Sequence).Scan(&sequence); err != nil || !sequence.Valid {
		return err
	}
	_, err := conn.ExecContext(ctx, "SELECT setval($1::regclass, $2)", sequence.String, highest)

	return err
}

func checkForeignKeys(ctx context.Context, conn *sql.Conn) error {
	rows, err := conn.QueryContext(ctx, `SELECT "table", parent, COUNT(*) FROM pragma_foreign_key_check GROUP BY 1, 2 ORDER BY 1, 2`)
	if err != nil {
		return err
	}
	defer rows.Close()

	missing := []string{}
	for rows.Next() {
		var table, parent string
		var count int
		if err := rows.Scan(&table, &parent, &count); err != nil {
			return err
		}
		missing = append(missing, fmt.Sprintf("%d rows of %s refer to rows of %s that do not exist", count, table, parent))
	}
	if len(missing) > 0 {
		return errors.New(strings.Join(missing, ", "))
	}

	return rows.Err()
}
