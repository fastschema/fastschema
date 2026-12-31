package schemastore

import (
	"context"
	stdsql "database/sql"
	"encoding/json"
	"fmt"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/schema"
)

// SourceRestore is the source of the first version after the restore of a backup.
const SourceRestore = "restore"

// NewSet returns the set for the content of schema files, which can come from anywhere.
func NewSet(files map[string]json.RawMessage) (Set, error) {
	set := make(Set, len(files))
	for name, content := range files {
		if err := checkFileName(name); err != nil {
			return nil, err
		}
		s := &schema.Schema{}
		if err := json.Unmarshal(content, s); err != nil {
			return nil, fmt.Errorf("schema '%s': %w", name, err)
		}
		set[name] = formatted(content)
	}

	return set, nil
}

// JSON returns the content of the files for another document.
func (s Set) JSON() (map[string]json.RawMessage, error) {
	files := make(map[string]json.RawMessage, len(s))
	for name, content := range s {
		if !json.Valid(content) {
			return nil, fmt.Errorf("schema '%s' is not valid JSON", name)
		}
		files[name] = content
	}

	return files, nil
}

// Builder returns the schemas of the set together with those of the app.
func (s Set) Builder(systemSchemas ...any) (*schema.Builder, error) {
	return schema.NewBuilderFromJSON("", s, systemSchemas...)
}

// Current returns the schemas that the app uses and their version.
func (s *Database) Current() (Set, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.current == nil {
		return nil, 0
	}

	return s.current.set, s.current.version
}

// StoreRestored makes the set the first version of a database that has no other one.
func StoreRestored(ctx context.Context, client db.Client, set Set, options Options) error {
	table := tableOf(client)
	if table == nil {
		return ErrNoTable
	}
	row, err := newRow(ctx, table, set, options)
	if err != nil {
		return err
	}
	row.Source, row.State, row.AppliedAt = SourceRestore, StateApplied, row.CreatedAt

	return table.insert(ctx, row)
}

// VersionCheck returns a function that fails if the current version in a transaction is
// another one.
func VersionCheck(dialectName string, version int64) func(ctx context.Context, tx *stdsql.Tx) error {
	return func(ctx context.Context, tx *stdsql.Tx) error {
		current := int64(0)
		query, args := sql.Dialect(dialectName).Select("version").From(sql.Table(fs.SchemaVersionTable)).
			Where(sql.EQ("state", StateApplied)).OrderBy(sql.Desc("version")).Limit(1).Query()
		if err := tx.QueryRowContext(ctx, query, args...).Scan(&current); err != nil {
			return fmt.Errorf("reading the table %s: %w", fs.SchemaVersionTable, err)
		}
		if current != version {
			return fmt.Errorf("the schemas were changed to version %d, but this app still uses version %d", current, version)
		}

		return nil
	}
}
