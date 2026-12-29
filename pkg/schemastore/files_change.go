package schemastore

import (
	"context"

	"github.com/fastschema/fastschema/db"
	fserrors "github.com/fastschema/fastschema/pkg/errors"
)

// filesDraft remembers the renames of its migration. The files do not tell them, so they
// are only known until the process ends.
type filesDraft struct {
	Draft

	files *Files
}

func (d *filesDraft) Commit(ctx context.Context, changes *db.Changes) error {
	if err := d.Draft.Commit(ctx, changes); err != nil {
		return err
	}
	d.files.mu.Lock()
	defer d.files.mu.Unlock()
	d.files.change = true

	return nil
}

func (d *filesDraft) Rollback(ctx context.Context, cause error) error {
	if err := d.Draft.Rollback(ctx, cause); err != nil {
		return err
	}
	d.files.mu.Lock()
	defer d.files.mu.Unlock()
	if d.files.change {
		d.files.undo = d.files.planned
	}
	d.files.change, d.files.planned = false, nil

	return nil
}

func (f *Files) Changes(changes *db.Changes) *db.Changes {
	f.mu.Lock()
	defer f.mu.Unlock()

	if !f.change && len(f.undo) == 0 {
		return changes
	}

	all := copyOf(changes)
	all.Undo = f.undo
	if f.change {
		all.Planned = func(renames []*db.RenameItem) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.planned = append(f.planned, renames...)
			return nil
		}
	}

	return all
}

// copyOf returns a copy that can be changed.
func copyOf(changes *db.Changes) *db.Changes {
	if changes == nil {
		return &db.Changes{}
	}
	all := *changes

	return &all
}

func (f *Files) Unfinished() error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if len(f.undo) == 0 {
		return nil
	}

	return fserrors.ServiceUnavailable("The last change of the schemas has failed, and these names in the database "+
		"may still be the new ones: %s. The next change or reload tries it again. Do not restart the app before: "+
		"it would create empty tables and columns with the old names. If it was restarted, stop it, and rename "+
		"them in the database", db.DescribeRenames(f.undo))
}

// migrated ends the change, or the way back from it.
func (f *Files) migrated() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.change, f.planned, f.undo = false, nil, nil
}
