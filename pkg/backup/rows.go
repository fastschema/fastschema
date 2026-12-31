package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"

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
		line = s.appendRow(line[:0], dialectName, values)
		if err := add(line); err != nil {
			return err
		}
	}

	return rows.Err()
}

// appendRow also looks whether the same kind of database would accept the values again.
func (s *source) appendRow(line []byte, dialectName string, values []any) []byte {
	line = append(line, '[')
	for i, field := range s.table.Fields {
		if i > 0 {
			line = append(line, ',')
		}
		value := values[i]
		if other, ok := s.reset[field.Name]; ok {
			value = other
		}
		start := len(line)
		line = appendValue(line, dialectName, field.Type, value)
		if isSpecial := line[start] == '{'; isSpecial || field.Type == schema.TypeBool {
			continue // The restore takes them as they are.
		}
		if reason := checkValue(dialectName, field, textOf(dialectName, field.Type, value)); reason != "" {
			s.problems.add(s.table.Name, field.Name, reason)
		}
	}

	return append(line, "]\n"...)
}

// parseRow is the reverse of appendRow.
//
// It reads one value after the other: a row of a hostile file can have millions of them.
func parseRow(line []byte, types []schema.FieldType, values []any, isSpecial []bool) error {
	decoder := json.NewDecoder(bytes.NewReader(line))
	if start, err := decoder.Token(); err != nil || start != json.Delim('[') {
		return errors.New("the row is not a JSON array")
	}
	var content json.RawMessage
	for i := range types {
		if !decoder.More() {
			return fmt.Errorf("the row has %d values, but the table has %d columns", i, len(types))
		}
		err := decoder.Decode(&content)
		if err == nil {
			values[i], isSpecial[i], err = parseValue(types[i], content)
		}
		if err != nil {
			return fmt.Errorf("column %d: %w", i+1, err)
		}
	}
	end, err := decoder.Token()
	if err != nil {
		return err
	}
	if end != json.Delim(']') {
		return fmt.Errorf("the row has more than %d values", len(types))
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("the row has more data after its end")
	}

	return nil
}

// rowParser parses the rows of all tables of a backup.
type rowParser struct {
	types     [][]schema.FieldType
	values    []any
	isSpecial []bool
}

func (p *rowParser) setInfo(info *Info) error {
	p.types = make([][]schema.FieldType, len(info.Tables))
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
