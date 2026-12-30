package backup

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
)

const (
	// maxProblems is how many values are named that the target cannot store.
	maxProblems = 20
	// maxBatchRows and maxBatchValues limit a statement. SQLite accepts 32766 values.
	maxBatchRows   = 200
	maxBatchValues = 30_000
	maxBatchBytes  = 1 << 20
	// txRows is how many rows a transaction writes at least.
	txRows = 5000
)

// Restore writes a backup to an empty database.
type Restore struct {
	// Open returns a new reader for the file, which is read twice.
	Open       func() (io.ReadCloser, error)
	Passphrase string
	// Client has the schemas of the backup, but the database has no tables yet.
	Client db.Client
	// Notes has what the target stores in another way than the source, after Check.
	Notes []string

	info   *Info
	tables []*target
}

// target is a table of the backup with the table that it is written to.
type target struct {
	stored   *entdbadapter.StoredTable
	fields   []*schema.Field // of the columns of the backup
	expected Count
}

// ReadInfo returns the description of a backup. It does not read the tables, so that it does
// not know whether the backup is complete.
func ReadInfo(r io.Reader, passphrase string) (info *Info, err error) {
	errStop := errors.New("stop")
	_, _, err = read(r, passphrase, visitor{info: func(i *Info) error { info = i; return errStop }})
	if errors.Is(err, errStop) {
		err = nil
	}

	return info, err
}

// Check reads the whole backup and compares it with the target. It writes nothing.
func (r *Restore) Check() (*Manifest, error) {
	stored, err := storedTables(r.Client)
	if err != nil {
		return nil, err
	}
	dialectName, rows := r.Client.Dialect(), &rowParser{}
	if err := checkNames(dialectName, stored); err != nil {
		return nil, err
	}
	problems, lostTimes := map[string]int{}, 0

	file, err := r.Open()
	if err != nil {
		return nil, err
	}
	defer file.Close()
	_, manifest, err := read(file, r.Passphrase, visitor{
		info: func(info *Info) error {
			r.info = info
			if err := rows.setInfo(info); err != nil {
				return err
			}
			return r.matchTables(stored)
		},
		row: func(table int, line []byte) error {
			if err := rows.parse(table, line); err != nil {
				return err
			}
			for i, field := range r.tables[table].fields {
				problem := ""
				if !rows.isSpecial[i] {
					problem = checkValue(dialectName, field, rows.values[i])
				} else if r.info.Database != dialectName {
					problem = "has a value that does not fit to its type " + field.Type.String()
				}
				if problem != "" {
					problem = fmt.Sprintf("the column %s of the table %s %s", field.Name, r.info.Tables[table].Name, problem)
					if len(problems) < maxProblems || problems[problem] > 0 {
						problems[problem]++
					}
				}
				if t, ok := rows.values[i].(time.Time); ok && !storedTime(dialectName, t).Equal(t) {
					lostTimes++
				}
			}
			return nil
		},
	})
	if err != nil {
		return nil, err
	}
	if len(problems) > 0 {
		lines := []string{}
		for _, problem := range slices.Sorted(maps.Keys(problems)) {
			lines = append(lines, fmt.Sprintf("- %s (rows: %d)", problem, problems[problem]))
		}
		return nil, fmt.Errorf("this database cannot store some values, nothing was written:\n%s", strings.Join(lines, "\n"))
	}
	for i, count := range manifest.Tables {
		r.tables[i].expected = count
	}
	if lostTimes > 0 {
		r.Notes = append(r.Notes, fmt.Sprintf("%d times have more digits for the fraction of a second than this database stores. They are cut", lostTimes))
	}

	return manifest, nil
}

// matchTables finds the table and the fields for each table of the backup.
func (r *Restore) matchTables(stored []*entdbadapter.StoredTable) error {
	byName := map[string]*entdbadapter.StoredTable{}
	for _, table := range stored {
		byName[table.Name] = table
	}
	r.tables = nil
	for _, table := range r.info.Tables {
		to := &target{stored: byName[table.Name]}
		if to.stored == nil || systemTables[to.stored.Schema].leftOut != "" {
			return fmt.Errorf("the table %s belongs to no schema of the backup and to none of this app. "+
				"If it is from a plugin, copy the plugins to this app first", table.Name)
		}
		for _, column := range table.Columns {
			at := slices.IndexFunc(to.stored.Fields, func(field *schema.Field) bool { return field.Name == column.Name })
			if at < 0 || to.stored.Fields[at].Type != column.Type || slices.Contains(to.fields, to.stored.Fields[at]) {
				return fmt.Errorf("the column %s of the table %s does not match the schemas of the backup", column.Name, table.Name)
			}
			to.fields = append(to.fields, to.stored.Fields[at])
		}
		for _, field := range to.stored.Fields {
			if !slices.Contains(to.fields, field) && !field.Optional && field.Default == nil {
				return fmt.Errorf("the backup does not have the required column %s of the table %s", field.Name, table.Name)
			}
		}
		r.tables = append(r.tables, to)
	}

	return nil
}
