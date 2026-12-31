package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/internal/backupkey"
)

const (
	// MinPassphrase is in characters. The backup has the hashes of all passwords, and
	// whoever has the file can try passphrases without a limit.
	MinPassphrase = 12
	maxPassphrase = 1024 // bytes
)

// CheckPassphrase returns an error if a passphrase must not be used for a new backup.
func CheckPassphrase(passphrase string) error {
	if utf8.RuneCountInString(passphrase) < MinPassphrase || len(passphrase) > maxPassphrase {
		return fmt.Errorf("the passphrase must have at least %d characters and at most %d bytes", MinPassphrase, maxPassphrase)
	}

	return nil
}

// Options describe a new backup.
type Options struct {
	Passphrase string
	AppVersion string
	Schemas    map[string]json.RawMessage // the content of the schema files by their names
	// Check runs in the snapshot, before any table is read. It can be nil.
	Check func(ctx context.Context, tx *sql.Tx) error
	// Progress is called after each table and from time to time during one. It can be nil.
	Progress func(progress Progress)
}

// Progress is what is in the backup until now.
type Progress struct {
	Tables, TablesTotal int
	Rows                int64
}

// progressRows is the number of rows between two calls of Options.Progress.
const progressRows = 1000

// Create writes a backup of the database of the client to w. All tables are read in one
// transaction that sees the database as it was at its beginning. The file is only complete
// if there is no error.
//
// PostgreSQL and MySQL do not block writers during that. Neither does SQLite with a
// write-ahead log, but its other journal modes do, see BlocksWriters.
func Create(ctx context.Context, w io.Writer, client db.Client, options Options) (*Info, *Manifest, error) {
	if err := CheckPassphrase(options.Passphrase); err != nil {
		return nil, nil, err
	}
	tables, err := storedTables(client)
	if err != nil {
		return nil, nil, err
	}
	txOptions := &sql.TxOptions{ReadOnly: true}
	if client.Dialect() != dialect.SQLite {
		txOptions.Isolation = sql.LevelRepeatableRead
	}
	tx, err := client.DB().BeginTx(ctx, txOptions)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the database: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := databaseTables(ctx, tx, client.Dialect())
	if err != nil {
		return nil, nil, err
	}
	notIncluded, err := compareTables(tables, existing)
	if err != nil {
		return nil, nil, err
	}
	if options.Check != nil {
		if err := options.Check(ctx, tx); err != nil {
			return nil, nil, err
		}
	}

	info := &Info{
		Format: formatName, FormatVersion: FormatVersion, AppVersion: options.AppVersion,
		Database: client.Dialect(), CreatedAt: time.Now().UTC(), Schemas: options.Schemas, NotIncluded: notIncluded,
	}
	var sources []*source
	sources, info.NotIncluded.LeftOut = chooseTables(tables)
	for _, from := range sources {
		table := &Table{Name: from.table.Name}
		for _, field := range from.table.Fields {
			table.Columns = append(table.Columns, Column{Name: field.Name, Type: field.Type})
		}
		info.Tables = append(info.Tables, table)
	}

	out, err := newWriter(w, options.Passphrase, backupkey.WorkFactor, info)
	if err != nil {
		return nil, nil, err
	}
	progress := Progress{TablesTotal: len(sources)}
	report := func() {
		if options.Progress != nil {
			options.Progress(progress)
		}
	}
	report()
	for _, from := range sources {
		if err := out.nextTable(); err != nil {
			return nil, nil, err
		}
		if err := from.copyRows(ctx, tx, client.Dialect(), func(line []byte) error {
			if progress.Rows++; progress.Rows%progressRows == 0 {
				report()
			}
			return out.addRow(line)
		}); err != nil {
			return nil, nil, fmt.Errorf("table %s: %w", from.table.Name, err)
		}
		out.manifest.Problems = append(out.manifest.Problems, from.problems.list...)
		progress.Tables++
		report()
	}
	manifest, err := out.close()

	return info, manifest, err
}

// BlocksWriters reports whether nobody can write while a backup reads the database.
func BlocksWriters(ctx context.Context, client db.Client) (bool, error) {
	if client.Dialect() != dialect.SQLite {
		return false, nil
	}
	var mode string
	err := client.DB().QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode)

	return !strings.EqualFold(mode, "wal"), err
}

// Verify reads a whole backup and checks that it is complete, unchanged and readable.
func Verify(r io.Reader, passphrase string) (*Info, *Manifest, error) {
	rows := &rowParser{}
	return read(r, passphrase, visitor{
		info: rows.setInfo,
		row:  func(table int, line []byte) error { return rows.parse(table, line) },
	})
}
