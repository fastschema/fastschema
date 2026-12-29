package schemastore

import (
	"context"
	"fmt"
	"strings"
)

// WriteFiles makes the schema files a copy of the current schemas. Files that were changed
// by hand are kept in the backup directory.
func (s *Database) WriteFiles() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.current == nil {
		return
	}
	if s.written == nil {
		s.written = s.previousSet()
	}
	backup, replaced, err := s.current.set.WriteDir(s.options.Dir, s.written)
	if len(replaced) > 0 {
		s.options.Logger.Warn(fmt.Sprintf(
			"schemas: these files differ from the schemas in the database and are replaced: %s. The old files are in %s. "+
				`To use them, stop the app and run "fastschema schema import --dir <directory>" with all schema files`,
			strings.Join(replaced, ", "), backup,
		))
	}
	if err != nil {
		s.options.Logger.Warn(fmt.Sprintf("schemas: the copy in %s cannot be written: %v", s.options.Dir, err))
		return
	}
	s.written = s.current.set
}

// previousSet returns the schemas of the version before the current one. The files are still
// a copy of them if the process of the last change was stopped or was an import.
func (s *Database) previousSet() Set {
	previous, err := s.table.previous(context.Background(), s.current.version)
	if err != nil || previous == nil {
		return nil
	}
	set, err := s.table.schemas(context.Background(), previous)
	if err != nil {
		return nil
	}

	return set
}
