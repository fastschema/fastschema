package schemastore

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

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
	all.Renames, all.AllRenamed = renameLog{s}, c.changes.Renamed
	if c.abandoned {
		all.Undo = c.changes.Planned
		return all
	}
	if c.interrupted {
		all.RenameTables, all.RenameFields = c.changes.RenameTables, c.changes.RenameFields
		all.RemovedJunctions, all.Resumed = c.changes.RemovedJunctions, len(c.changes.Planned) > 0
	}

	return all
}

// renameLog stores the renames of a change in its version.
type renameLog struct{ store *Database }

// Planned adds renames, because an interrupted migration can have planned some before.
func (l renameLog) Planned(renames []*db.RenameItem) error {
	return l.update(func(c *storedChanges) {
		c.Planned = append(without(c.Planned, renames), renames...)
	})
}

func (l renameLog) Done() error {
	return l.update(func(c *storedChanges) { c.Renamed = len(c.Planned) > 0 })
}

func (l renameLog) Undone(renames []*db.RenameItem) error {
	return l.update(func(c *storedChanges) {
		c.Planned = without(c.Planned, renames)
		c.Renamed = c.Renamed && len(c.Planned) > 0
	})
}

func without(renames, others []*db.RenameItem) []*db.RenameItem {
	return utils.Filter(renames, func(rename *db.RenameItem) bool {
		return !slices.ContainsFunc(others, func(other *db.RenameItem) bool { return *other == *rename })
	})
}

func (l renameLog) update(edit func(c *storedChanges)) error {
	s := l.store
	s.mu.Lock()
	defer s.mu.Unlock()

	c := s.change
	if c == nil || c.state != StatePending {
		return fmt.Errorf("the change of the schemas has ended before its migration")
	}
	before, err := json.Marshal(c.changes)
	if err != nil {
		return err
	}
	changes := c.changes
	edit(&changes)
	text, err := json.Marshal(changes)
	if err != nil || string(text) == string(before) {
		return err
	}
	changed, err := s.table.change(context.Background(), c.version, s.owner, map[string]any{"changes": string(text)})
	if err != nil {
		return fmt.Errorf("storing the renames of the change: %w", err)
	}
	if !changed {
		// MySQL does not count a row that already has the value, after a lost answer.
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
