package schemastore

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/schema"
)

// OpenImport is Open for schemas that replace the current ones. These do not have to be
// valid, so that an import can correct them. If they are not equal, ImportDraft returns
// the change.
func (s *Database) OpenImport(ctx context.Context, client db.Client, set Set, removeMissing bool) (Difference, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.connect(ctx, client); err != nil {
		return Difference{}, err
	}

	var current *version
	if s.hasRows {
		last, err := s.table.last(ctx)
		if err != nil {
			return Difference{}, err
		}
		if last != nil && last.State == StatePending {
			return Difference{}, fmt.Errorf("the change to version %d of the schemas is not finished. "+
				`Start the app to complete it, "fastschema schema status" shows the result`, last.Version)
		}
		if last != nil {
			s.base = last.Version
		}
		if current, err = s.table.current(ctx); err != nil {
			return Difference{}, err
		}
	}
	if current == nil {
		s.loaded, s.source = &state{set: set}, SourceCLI
		return Set{}.Difference(set), nil
	}

	stored, err := s.table.schemas(ctx, current)
	var bad *BadVersionError
	if errors.As(err, &bad) {
		s.options.Logger.Warn(fmt.Sprintf("schemas: %v. The import replaces it", bad))
	} else if err != nil {
		return Difference{}, err
	}

	difference := stored.Difference(set)
	if len(difference.Removed) > 0 && !removeMissing {
		return difference, fmt.Errorf("these schemas of the database are not in the directory: %s. "+
			"The import has to have all schemas, use --remove-missing to remove them. Their tables stay",
			strings.Join(difference.Removed, ", "))
	}

	s.current = &state{version: current.Version, set: stored}
	s.loaded = s.current
	if bad != nil || !difference.IsEmpty() || current.Source == SourceFiles {
		s.draft = &databaseDraft{store: s, base: stored, last: s.base, set: set, source: SourceCLI}
	}

	return difference, nil
}

// ImportDraft returns the change of OpenImport, or nil.
func (s *Database) ImportDraft() Draft {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.draft == nil {
		return nil
	}

	return s.draft
}

// StoredBuilder returns the schemas from before an import.
func (s *Database) StoredBuilder(systemSchemas ...any) (*schema.Builder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.draft == nil {
		return schema.NewBuilderFromJSON(s.options.Dir, nil, systemSchemas...)
	}

	return schema.NewBuilderFromJSON(s.options.Dir, s.draft.base, systemSchemas...)
}
