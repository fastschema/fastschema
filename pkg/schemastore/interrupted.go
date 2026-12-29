package schemastore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
)

// takeOver returns the current version. If a later one is pending, it waits until the other
// process has finished it or has stopped. In the second case the change belongs to this
// process.
func (s *Database) takeOver(ctx context.Context) (*version, error) {
	for end := time.Now().Add(takeOverTime); ; {
		last, err := s.table.last(ctx)
		if err != nil {
			return nil, err
		}
		if last == nil || last.State != StatePending {
			return s.table.current(ctx)
		}

		now, err := s.table.now(ctx)
		if err != nil {
			return nil, err
		}
		if last.LeaseUntil < now {
			claimed, err := s.table.claim(ctx, last.Version, now, now+leaseTime.Milliseconds(), s.owner)
			if err != nil {
				return nil, err
			}
			if claimed {
				return nil, s.resume(ctx, last)
			}
			continue
		}

		if time.Now().After(end) {
			return nil, fmt.Errorf(
				"another process is changing the schemas of this database to version %d. "+
					"Several instances of the app with one database are not supported", last.Version,
			)
		}
		s.options.Logger.Info(fmt.Sprintf(
			"schemas: version %d is not finished, waiting until its process has stopped or finished it", last.Version,
		))
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(max(takeOverStep, min(leaseTime, time.Duration(last.LeaseUntil-now)*time.Millisecond))):
		}
	}
}

// resume makes an interrupted change the one of this process.
func (s *Database) resume(ctx context.Context, v *version) error {
	set, err := s.table.schemas(ctx, v)
	stored := storedChanges{}
	// They are also needed to undo the renames.
	if e := json.Unmarshal([]byte(v.Changes), &stored); e != nil && err == nil {
		err = &BadVersionError{Version: v.Version, Err: fmt.Errorf("its renames: %w", e)}
	}
	changes := &db.Changes{
		RenameTables: stored.RenameTables, RenameFields: stored.RenameFields, RemovedJunctions: stored.RemovedJunctions,
		Resumed: true,
	}
	s.begin(&change{version: v.Version, set: set, changes: changes, interrupted: true})
	if err == nil {
		s.loaded = &state{version: v.Version, set: set}
		s.options.Logger.Warn(fmt.Sprintf(
			"schemas: the change to version %d was interrupted and is completed now", v.Version,
		))
		return nil
	}

	var bad *BadVersionError
	if !errors.As(err, &bad) {
		return err
	}

	return s.giveUp(ctx, err)
}

// Resume returns the renames that the migration of the start needs because of an
// interrupted change, or nil. The change can be given up if it cannot be completed.
func (s *Database) Resume() (changes *db.Changes, canGiveUp bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.change != nil && s.change.interrupted && s.change.state == StatePending {
		return s.change.changes, true
	}

	return s.undo, false
}

// GiveUp marks the interrupted change as failed and goes back to the schemas from before.
// Resume then returns the renames that undo those of the change.
func (s *Database) GiveUp(ctx context.Context, cause error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.giveUp(ctx, cause)
}

func (s *Database) giveUp(ctx context.Context, cause error) error {
	c := s.change
	s.undo = reversed(c.changes)
	s.options.Logger.Errorf("schemas: the interrupted change to version %d cannot be completed: %v. "+
		"The app uses the version from before", c.version, cause)
	s.finish(ctx, StateFailed, cause)

	stored, err := s.table.current(ctx)
	if err != nil {
		return err
	}
	if stored == nil {
		return fmt.Errorf("the table %s has no other version", fs.SchemaVersionTable)
	}
	set, err := s.table.schemas(ctx, stored)
	if err != nil {
		return err
	}
	s.loaded = &state{version: stored.Version, set: set}
	s.current = s.loaded

	return nil
}

// reversed returns the renames back.
func reversed(changes *db.Changes) *db.Changes {
	back := &db.Changes{Undo: true}
	names := map[string]string{}
	for _, rename := range changes.RenameTables {
		names[rename.From] = rename.To
		item := *rename
		item.From, item.To = rename.To, rename.From
		back.RenameTables = append(back.RenameTables, &item)
	}
	for _, rename := range changes.RenameFields {
		item := *rename
		item.From, item.To = rename.To, rename.From
		if table, ok := names[rename.SchemaNamespace]; ok {
			item.SchemaNamespace = table
		}
		back.RenameFields = append(back.RenameFields, &item)
	}

	return back
}
