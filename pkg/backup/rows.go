package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	dialectsql "entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/schema"
)

func (s *source) copyRows(ctx context.Context, tx *sql.Tx, dialectName string, add func(line []byte) error) error {
	columns := make([]string, len(s.table.Fields))
	for i, field := range s.table.Fields {
		columns[i] = field.Name
	}
	query, _ := dialectsql.Dialect(dialectName).Select(columns...).From(dialectsql.Table(s.table.Name)).Query()

	// Without a prepared statement, MySQL returns texts, and rounds the numbers in them.
	statement, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return err
	}
	defer statement.Close()
	rows, err := statement.QueryContext(ctx)
	if err != nil {
		return err
	}
	defer rows.Close()

	values, targets := make([]any, len(columns)), make([]any, len(columns))
	for i := range values {
		targets[i] = &values[i]
	}
	var line []byte
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return err
		}
		if line, err = appendRow(line[:0], dialectName, s, values); err != nil {
			return err
		}
		if err := add(line); err != nil {
			return err
		}
	}

	return rows.Err()
}

func appendRow(line []byte, dialectName string, s *source, values []any) (_ []byte, err error) {
	line = append(line, '[')
	for i, field := range s.table.Fields {
		if i > 0 {
			line = append(line, ',')
		}
		value := values[i]
		if other, ok := s.reset[field.Name]; ok {
			value = other
		}
		if line, err = appendValue(line, dialectName, field.Type, value); err != nil {
			return nil, fmt.Errorf("column %s: %w", field.Name, err)
		}
	}

	return append(line, "]\n"...), nil
}

// parseRow is the reverse of appendRow.
func parseRow(line []byte, types []schema.FieldType, values []any, isSpecial []bool) error {
	row := []json.RawMessage{}
	if err := json.Unmarshal(line, &row); err != nil {
		return err
	}
	if len(row) != len(types) {
		return fmt.Errorf("the row has %d values, but the table has %d columns", len(row), len(types))
	}
	for i, content := range row {
		var err error
		if values[i], isSpecial[i], err = parseValue(types[i], content); err != nil {
			return fmt.Errorf("column %d: %w", i+1, err)
		}
	}

	return nil
}

// rowParser parses the rows of all tables of a backup.
type rowParser struct {
	info      *Info
	types     [][]schema.FieldType
	values    []any
	isSpecial []bool
}

func newRowParser() *rowParser { return &rowParser{} }

func (p *rowParser) setInfo(info *Info) error {
	p.info, p.types = info, make([][]schema.FieldType, len(info.Tables))
	for i, table := range info.Tables {
		for _, column := range table.Columns {
			if !column.Type.Valid() || column.Type.IsRelationType() {
				return fmt.Errorf("the column %s of the table %s has no type", column.Name, table.Name)
			}
			p.types[i] = append(p.types[i], column.Type)
		}
	}

	return nil
}

func (p *rowParser) parse(table int, line []byte) error {
	types := p.types[table]
	if len(p.values) < len(types) {
		p.values, p.isSpecial = make([]any, len(types)), make([]bool, len(types))
	}

	return parseRow(line, types, p.values[:len(types)], p.isSpecial[:len(types)])
}
