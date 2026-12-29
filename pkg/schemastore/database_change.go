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

	all := copyOf(changes)
	if c.abandoned {
		all.Undo = c.changes.Planned
		return all
	}
	if c.interrupted {
		all.RenameTables, all.RenameFields = c.changes.RenameTables, c.changes.RenameFields
		all.RemovedJunctions, all.Resumed = c.changes.RemovedJunctions, true
	}
	all.Planned = s.storePlanned

	return all
}

// storePlanned adds the renames of a migration to the version. An interrupted migration can
// have planned some of them before.
func (s *Database) storePlanned(renames []*db.RenameItem) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	c := s.change
	if c == nil || c.state != StatePending {
		return fmt.Errorf("the change of the schemas has ended before its migration")
	}
	for _, rename := range renames {
		if !slices.ContainsFunc(c.changes.Planned, func(known *db.RenameItem) bool { return *known == *rename }) {
			c.changes.Planned = append(c.changes.Planned, rename)
		}
	}
	text, err := json.Marshal(c.changes)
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
