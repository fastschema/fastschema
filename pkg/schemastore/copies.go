package schemastore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
)

// NewFilesWithCopy returns the store for a directory that also keeps a copy in the
// database. Only the commands for the schemas read it. The copy must not disturb an app
// that does not need it, so its errors are warnings.
func NewFilesWithCopy(options Options) *Files {
	return &Files{dir: options.Dir, copies: &copies{options: options}}
}

type copies struct {
	options Options
	started bool
	empty   bool // the files are missing, not removed
}

// Migrated stores the copy if the schemas have changed.
func (f *Files) Migrated(ctx context.Context, client db.Client) error {
	if f.copies == nil {
		return nil
	}
	if err := f.copies.store(ctx, client); err != nil {
		f.copies.options.Logger.Warn(fmt.Sprintf("schemas: the database has no copy of the current schemas: %v", err))
	}
	f.copies.started = true

	return nil
}

func (f *Files) Close() {}

const renamedHint = "If the app was stopped after a failed rename, their content is under the new names: " +
	"stop the app, and rename them in the database"

// ExplainStart adds to the error of a start why the migration can have failed. The names are
// what it would have created.
func (f *Files) ExplainStart(ctx context.Context, client db.Client, names []string, cause error) error {
	files, filesErr := ReadDir(f.dir)
	table := tableOf(client)
	current, err := table.current(ctx)
	if filesErr != nil || err != nil || current == nil {
		return cause
	}
	stored, err := table.schemas(ctx, current)
	missing := stored.usedNames(files, names)
	if err != nil || len(missing) == 0 {
		return cause
	}

	return fmt.Errorf("%w. These tables and columns are missing in the database, although the last schemas had them: %s. %s",
		cause, strings.Join(missing, ", "), renamedHint)
}

func (c *copies) store(ctx context.Context, client db.Client) error {
	// With manual migrations, the table does not exist until somebody creates it.
	if exists, err := tableExists(ctx, client); err != nil || !exists {
		return err
	}
	files, err := ReadDir(c.options.Dir)
	if err != nil {
		return err
	}

	table := tableOf(client)
	last, current, err := table.ends(ctx)
	if err != nil {
		return err
	}
	if !c.started {
		if last != nil && last.State == StatePending {
			names, stored := "", storedChanges{}
			if err := json.Unmarshal([]byte(last.Changes), &stored); err == nil && len(stored.Planned) > 0 {
				names = ". Its renames can be in the database, so the content can be under other names: " +
					db.DescribeRenames(stored.Planned)
			}
			c.options.Logger.Warn(fmt.Sprintf("schemas: the change to version %d in the database was not finished. "+
				"It is ignored, because SCHEMA_STORE is files%s", last.Version, names))
		}
		if err := c.compare(ctx, table, current, files, createdBy(client)); err != nil {
			return err
		}
	}
	if current == nil && len(files) == 0 {
		return nil
	}
	// The copy is what a restored database has, so an empty directory must not replace it.
	if c.empty = c.empty && len(files) == 0; c.empty {
		return nil
	}

	for try := 0; ; try++ {
		row, err := newRow(ctx, table, files, c.options)
		if err != nil {
			return err
		}
		if current != nil && current.Checksum == row.Checksum {
			return nil
		}
		row.State, row.Source, row.AppliedAt = StateApplied, SourceFiles, row.CreatedAt
		row.Owner = fmt.Sprintf("files-%d", row.CreatedAt)
		if err = table.insert(ctx, row); err == nil {
			return table.prune(ctx, c.options.KeepVersions)
		}
		if !errors.Is(err, errTaken) || try == 2 {
			return err
		}
	}
}

// compare tells at the start how the files and the last version differ.
func (c *copies) compare(ctx context.Context, table *table, current *version, files Set, created []string) error {
	if current == nil {
		return nil
	}

	stored, err := table.schemas(ctx, current)
	if err != nil {
		var bad *BadVersionError
		if errors.As(err, &bad) {
			c.options.Logger.Warn(fmt.Sprintf("schemas: %v. It is only a copy, the files are used", bad))
			return nil
		}
		return err
	}
	if missing := stored.usedNames(files, created); len(missing) > 0 {
		c.options.Logger.Warn(fmt.Sprintf("schemas: these tables and columns were missing in the database and are created "+
			"empty now, although the last schemas had them: %s. %s", strings.Join(missing, ", "), renamedHint))
	}
	if len(files) == 0 && len(stored) > 0 {
		c.empty = true
		c.options.Logger.Warn(fmt.Sprintf("schemas: %s has no schema files, but the database has a copy of %d schemas. "+
			`To use them, stop the app and run "fastschema schema export"`, c.options.Dir, len(stored)))
		return nil
	}
	if difference := stored.Difference(files); !difference.IsEmpty() && current.Source != SourceFiles {
		c.options.Logger.Warn(fmt.Sprintf("schemas: the files differ from the schemas in the database (%s). "+
			"The files are used, because SCHEMA_STORE is files. %s has the others as version %d",
			difference, fs.SchemaVersionTable, current.Version))
	}

	return nil
}
