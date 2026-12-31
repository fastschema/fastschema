package schemastore

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/fastschema/fastschema/db"
	fserrors "github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
)

// Changes returns nil without a change of this process, so that the start knows that there
// is nothing to migrate.
func (s *Database) Changes(changes *db.Changes) *db.Changes {
	s.mu.Lock()
	defer s.mu.Unlock()

	c := s.change
	if c == nil || c.state != StatePending {
		return changes
	}

	all := &db.Changes{}
	if changes != nil {
		*all = *changes
	}
	all.Renames, all.Earlier, all.Undo = renameLog{s}, c.changes.RenameState, c.abandoned
	if c.interrupted && !c.abandoned {
		all.RenameTables, all.RenameFields = c.changes.RenameTables, c.changes.RenameFields
		all.RemovedJunctions, all.RemovedColumns = c.changes.RemovedJunctions, c.changes.RemovedColumns
	}

	return all
}

// renameLog stores the renames of a change in its version.
type renameLog struct{ store *Database }

func (l renameLog) Before(state db.RenameState) error { return l.store.keepRenames(state, false) }

func (l renameLog) After(state db.RenameState) error { return l.store.keepRenames(state, true) }

// keepRenames always writes the row: after an error, nobody knows what it has.
func (s *Database) keepRenames(state db.RenameState, reached bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	c := s.change
	if c == nil || c.state != StatePending {
		return fmt.Errorf("the change of the schemas has ended before its migration")
	}
	if reached {
		c.changes.RenameState = state
	}
	changes := c.changes
	changes.RenameState = state
	text, err := json.Marshal(changes)
	if err != nil {
		return err
	}
	changed, err := s.table.change(context.Background(), c.version, s.owner, map[string]any{"changes": string(text)})
	if err != nil {
		return fmt.Errorf("storing the renames of the change: %w", err)
	}
	if !changed {
		// MySQL does not count a row that already has the value.
		if stored, err := s.table.get(context.Background(), c.version); err != nil || stored == nil || stored.Owner != s.owner {
			return conflict()
		}
	}
	c.changes = changes

	return nil
}

func (s *Database) Unfinished() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.unfinished()
}

func (s *Database) unfinished() error {
	c := s.change
	if c == nil || c.state != StatePending || !c.abandoned {
		return nil
	}

	return fserrors.ServiceUnavailable("The last change of the schemas has failed, and the database is not back to "+
		"the schemas from before. %sThe next change or reload tries it again, or a restart of the app",
		utils.If(len(c.changes.Planned) == 0, "",
			"These names may still be the new ones: "+db.DescribeRenames(c.changes.Planned)+". "))
}
