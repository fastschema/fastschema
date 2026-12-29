package schemastore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"

	"github.com/fastschema/fastschema/db"
	fserrors "github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
)

// change is a version that this process makes.
type change struct {
	version     int64
	set         Set // nil if the stored one cannot be used
	changes     storedChanges
	interrupted bool // by the end of another process

	// state is pending until the migration has a result. After that, the change only waits
	// for the database to store it.
	state     string
	abandoned bool // the tables of the version before are needed
	err       string
	stop      func() // of the lease
}

func (c *change) abandon(cause error) {
	c.abandoned = true
	if cause != nil {
		c.err = storedError(cause)
	}
}

// storedChanges is the JSON of the changes of a version.
type storedChanges struct {
	RenameTables     []*db.RenameItem `json:"rename_tables,omitempty"`
	RenameFields     []*db.RenameItem `json:"rename_fields,omitempty"`
	RemovedJunctions []string         `json:"removed_junctions,omitempty"`
	// Planned are the renames that the migration does. They are stored before the first one,
	// because the others do not tell what was already done or is not possible.
	Planned []*db.RenameItem `json:"planned,omitempty"`
	// Renamed is set when all of them are done.
	Renamed bool `json:"renamed,omitempty"`
}

// databaseDraft is a draft in memory.
type databaseDraft struct {
	store     *Database
	base      Set
	last      int64 // the last version, of any state, when the draft was made
	set       Set
	createdBy string
	source    string
	committed bool
}

// NewDraft always keeps the current schemas, because they are a version of their own.
func (s *Database) NewDraft(ctx context.Context, options DraftOptions) (Draft, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.unfinished(); err != nil {
		return nil, err
	}
	if s.change != nil && (s.change.state == StatePending || !s.tryFinish(ctx)) {
		return nil, fserrors.ServiceUnavailable("The last change of the schemas is not finished yet. Try it again later, or restart the app to finish it")
	}
	if s.current == nil {
		return nil, fserrors.ServiceUnavailable("The schemas are not in the database yet, start the app first")
	}
	last, err := s.checkCurrent(ctx)
	if err != nil {
		return nil, err
	}

	return &databaseDraft{
		store: s, base: s.current.set, last: last, set: maps.Clone(s.current.set), createdBy: options.CreatedBy, source: SourceAPI,
	}, nil
}

// checkCurrent returns the number of the last version, or an error if another process has
// changed the schemas.
func (s *Database) checkCurrent(ctx context.Context) (int64, error) {
	last, stored, err := s.table.ends(ctx)
	if err != nil {
		return 0, err
	}
	if last == nil || last.State == StatePending || stored == nil || stored.Version != s.current.version {
		return 0, conflict()
	}

	return last.Version, nil
}

func conflict() error {
	return fserrors.Conflict(
		"The schemas in the database were changed by another process. Restart the app to use them. " +
			"Several instances of the app with one database cannot change schemas",
	)
}

func (d *databaseDraft) Save(s *schema.Schema) error {
	content, err := s.FileContent()
	if err != nil {
		return err
	}
	d.set[s.Name] = content

	return nil
}

func (d *databaseDraft) Remove(name string) error {
	if !d.set.has(name) {
		return fmt.Errorf("schema '%s': %w", name, os.ErrNotExist)
	}
	delete(d.set, name)

	return nil
}

func (d *databaseDraft) Builder(systemSchemas ...any) (*schema.Builder, error) {
	return schema.NewBuilderFromJSON(d.store.options.Dir, d.set, systemSchemas...)
}

// checkNames refuses new names that would be the file of another schema on a system that
// does not distinguish upper and lower case.
func (d *databaseDraft) checkNames() error {
	files := map[string]string{}
	for _, name := range d.set.names() {
		file := strings.ToLower(name)
		if other, ok := files[file]; ok && (!d.base.has(name) || !d.base.has(other)) {
			return fserrors.BadRequest("The names of the schemas '%s' and '%s' differ only in upper and lower case", other, name)
		}
		files[file] = name
	}

	return nil
}

// Commit stores the draft as a pending version.
func (d *databaseDraft) Commit(ctx context.Context, changes *db.Changes) error {
	s := d.store
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := d.checkNames(); err != nil {
		return err
	}
	if changes == nil {
		changes = &db.Changes{}
	}
	stored := storedChanges{
		RenameTables: changes.RenameTables, RenameFields: changes.RenameFields, RemovedJunctions: changes.RemovedJunctions,
	}
	text, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	row, err := s.newRow(ctx, d.set, d.source, d.last)
	if err != nil {
		return err
	}
	row.Changes, row.CreatedBy, row.LeaseUntil = string(text), d.createdBy, row.CreatedAt+leaseTime.Milliseconds()
	if err := s.table.insert(ctx, row); errors.Is(err, errTaken) {
		return conflict()
	} else if err != nil {
		return err
	}
	s.begin(&change{version: row.Version, set: d.set, changes: stored})
	d.committed = true
	if d == s.draft {
		s.loaded = &state{version: row.Version, set: d.set}
	}

	return nil
}

// Rollback goes back to the version before. The one of the draft is marked as failed by
// Migrated: until the tables are the old ones again, the next start has to know that a
// change was not finished.
func (d *databaseDraft) Rollback(_ context.Context, cause error) error {
	if !d.committed {
		return nil
	}
	d.store.mu.Lock()
	defer d.store.mu.Unlock()
	if c := d.store.change; c != nil && c.state == StatePending {
		c.abandon(cause)
	}

	return nil
}
