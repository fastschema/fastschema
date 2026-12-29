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
		s.written = s.previousSet(s.current.version)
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

// compareFiles tells before the migration that the files are not a copy of the loaded
// version, because the migration can fail for this reason.
func (s *Database) compareFiles() {
	files, err := ReadDir(s.options.Dir)
	if err != nil {
		return // WriteFiles reports it.
	}
	if s.otherFiles = files.notIn(s.loaded.set, s.previousSet(s.loaded.version)); len(s.otherFiles) > 0 {
		s.options.Logger.Warn(fmt.Sprintf("schemas: these files differ from version %d in the database, which the app uses: %s",
			s.loaded.version, strings.Join(s.otherFiles, ", ")))
	}
}

// OtherFiles returns the names of the schemas whose files were not a copy when the store was
// opened, for example because an older version of the app has changed them.
func (s *Database) OtherFiles() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.otherFiles
}

// previousSet returns the schemas of the version before the given one. The files are still
// a copy of them if the process of the last change was stopped or was an import.
func (s *Database) previousSet(version int64) Set {
	previous, err := s.table.previous(context.Background(), version)
	if err != nil || previous == nil {
		return nil
	}
	set, err := s.table.schemas(context.Background(), previous)
	if err != nil {
		return nil
	}

	return set
}
