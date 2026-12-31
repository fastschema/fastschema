package backup

import (
	"context"
	"database/sql"
	"fmt"

	dialectsql "entgo.io/ent/dialect/sql"
)

// batch writes the rows of a table with several rows in a statement and several statements
// in a transaction.
type batch struct {
	conn    *sql.Conn
	dialect string
	tx      *sql.Tx

	table   int
	name    string
	columns []string
	args    []any
	rows    int
	bytes   int
	inTx    int // rows of the transaction
	written int // rows of the table
	err     error
}

func (b *batch) begin(table int, to *target) {
	b.table, b.name, b.written, b.columns = table, to.stored.Name, 0, make([]string, len(to.fields))
	for i, field := range to.fields {
		b.columns[i] = field.Name
	}
}

func (b *batch) add(ctx context.Context, values []any, size int) error {
	b.args = append(b.args, values...)
	b.rows++
	b.bytes += size
	if b.rows < maxBatchRows && len(b.args)+len(values) <= maxBatchValues && b.bytes < maxBatchBytes {
		return nil
	}

	return b.flush(ctx)
}

func (b *batch) flush(ctx context.Context) (err error) {
	if b.rows == 0 {
		return nil
	}
	if b.tx == nil {
		if b.tx, err = b.conn.BeginTx(ctx, nil); err != nil {
			return err
		}
	}
	insert := dialectsql.Dialect(b.dialect).Insert(b.name).Columns(b.columns...)
	for i := range b.rows {
		insert.Values(b.args[i*len(b.columns) : (i+1)*len(b.columns)]...)
	}
	query, args := insert.Query()
	if _, err := b.tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("rows %d to %d: %w", b.written+1, b.written+b.rows, err)
	}
	b.written += b.rows
	b.inTx += b.rows
	clear(b.args)
	b.args, b.rows, b.bytes = b.args[:0], 0, 0
	if b.inTx < txRows {
		return nil
	}

	return b.commit()
}

func (b *batch) commit() error {
	if b.tx == nil {
		return nil
	}
	tx := b.tx
	b.tx, b.inTx = nil, 0
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("the end of a transaction: %w", err)
	}

	return nil
}

func (b *batch) end(ctx context.Context) error {
	if err := b.flush(ctx); err != nil {
		return err
	}

	return b.commit()
}

func (b *batch) rollback() {
	if b.tx != nil {
		_ = b.tx.Rollback()
	}
}
