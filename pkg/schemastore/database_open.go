package schemastore

import (
	"context"
	"errors"
	"fmt"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
)

// Open reads the current schemas. If the database has none, they are the ones of the
// files. If a process was stopped during a change, the change belongs to this process now
// and the current schemas are the changed ones, see Resume.
func (s *Database) Open(ctx context.Context, client db.Client) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.connect(ctx, client); err != nil {
		return err
	}
	if !s.hasRows {
		return s.openFiles()
	}

	current, err := s.takeOver(ctx)
	if err != nil || s.loaded != nil {
		return err
	}

	if current != nil {
		s.base = current.Version
	}
	if last, err := s.table.last(ctx); err != nil {
		return err
	} else if last != nil && last.State == StateFailed {
		s.base = last.Version
	}

	if current != nil && current.Source == SourceFiles {
		// The files were the store until now.
		files, err := ReadDir(s.options.Dir)
		if err != nil {
			return err
		}
		if len(files) > 0 {
			s.loaded = &state{set: files}
			return nil
		}
	}
	if current == nil {
		return s.openFiles()
	}

	set, err := s.table.schemas(ctx, current)
	if err != nil {
		var bad *BadVersionError
		if errors.As(err, &bad) {
			if previous, e := s.table.previous(ctx, current.Version); e == nil && previous != nil {
				bad.Previous = previous.Version
			}
		}
		return err
	}
	if current.Source == SourceFiles {
		// Only the database was restored. A new version makes it the store.
		s.loaded = &state{set: set}
		return nil
	}
	s.loaded = &state{version: current.Version, set: set}

	return nil
}

func (s *Database) connect(ctx context.Context, client db.Client) (err error) {
	if s.table = tableOf(client); s.table == nil {
		return errors.New("the client of the database has no connections for the schemas")
	}
	s.hasRows, err = tableExists(ctx, client)

	return err
}

func (s *Database) openFiles() error {
	files, err := ReadDir(s.options.Dir)
	if err != nil {
		return err
	}
	s.loaded = &state{set: files}

	return nil
}

// IsStored reports whether the current schemas are in the database. If not, they are the
// ones of the files, which Migrated stores.
func (s *Database) IsStored() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.current != nil
}

// HasCurrent reports whether the loaded schemas are a version in the database.
func (s *Database) HasCurrent() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.loaded != nil && s.loaded.version > 0
}

// ErrNoTable is the error if the table does not exist.
var ErrNoTable = fmt.Errorf("the table %s does not exist", fs.SchemaVersionTable)

// storeFiles makes the files the first version of this store.
func (s *Database) storeFiles(ctx context.Context, client db.Client) (err error) {
	if s.hasRows, err = tableExists(ctx, client); err != nil {
		return err
	}
	if !s.hasRows {
		return ErrNoTable
	}

	row, err := s.newRow(ctx, s.loaded.set, s.source, s.base)
	if err != nil {
		return err
	}
	row.State, row.AppliedAt = StateApplied, row.CreatedAt
	if err := s.table.insert(ctx, row); errors.Is(err, errTaken) {
		return conflict()
	} else if err != nil {
		return err
	}
	s.loaded.version = row.Version
	s.options.Logger.Info(fmt.Sprintf(
		"schemas: the %d schemas are stored as version %d in the database, which has the current schemas from now on",
		len(s.loaded.set), row.Version,
	))

	return nil
}
