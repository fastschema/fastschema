package schemastore

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	fserrors "github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
)

// Options are the same for all stores that use the table.
type Options struct {
	Dir            string // of the schema files
	KeepVersions   int
	AppVersion     string
	SystemChecksum string
	Logger         logger.Logger
}

// Database is the store with a row for each version of all schemas. A change is stored as
// a pending version before the migration, so that the next start can complete it if the
// process is stopped. The directory of the schema files has a copy.
type Database struct {
	options Options
	owner   string // of the versions of this process

	mu      sync.Mutex
	table   *table
	hasRows bool // the table exists

	current *state         // what the app uses
	loaded  *state         // what the last call of Builder returned
	change  *change        // the version of this process that is not finished
	draft   *databaseDraft // see OpenImport
	source  string         // of the first version
	base    int64          // the last version, of any state, when loaded was read
	written Set            // the copy that this process has written

	otherFiles []string // see OtherFiles
}

var _ Store = (*Database)(nil)

// state has the schemas of a version. The version is 0 if they are not stored yet.
type state struct {
	version int64
	set     Set
}

// NewDatabase returns the store. It needs a call of Open.
func NewDatabase(options Options) *Database {
	return &Database{options: options, owner: uuid.NewString(), source: SourceImport}
}

func (s *Database) Builder(ctx context.Context, systemSchemas ...any) (*schema.Builder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.load(ctx); err != nil {
		return nil, err
	}

	return schema.NewBuilderFromJSON(s.options.Dir, s.loaded.set, systemSchemas...)
}

// load sets the schemas that the app has to use now.
func (s *Database) load(ctx context.Context) error {
	if s.draft != nil && !s.draft.committed {
		s.loaded = &state{set: s.draft.set}
		return nil
	}
	if s.change != nil && s.change.state == StatePending && !s.change.abandoned {
		s.loaded = &state{version: s.change.version, set: s.change.set}
		return nil
	}
	if s.current == nil {
		return nil // Set by Open.
	}

	stored, err := s.table.current(ctx)
	if err != nil {
		return err
	}
	if stored == nil || stored.Version == s.current.version {
		s.loaded = s.current
		return nil
	}

	set, err := s.table.schemas(ctx, stored)
	if err != nil {
		return err
	}
	s.options.Logger.Info(fmt.Sprintf("schemas: another process has stored version %d", stored.Version))
	s.loaded = &state{version: stored.Version, set: set}

	return nil
}

func (s *Database) Has(_ context.Context, name string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// The names are also those of files, for which not every system distinguishes upper and
	// lower case.
	return slices.ContainsFunc(s.set().names(), func(existing string) bool {
		return strings.EqualFold(existing, name)
	}), nil
}

func (s *Database) Read(_ context.Context, name string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	set := s.set()
	for _, existing := range set.names() {
		if existing == name || !set.has(name) && strings.EqualFold(existing, name) {
			return formatted(set[existing]), nil
		}
	}

	return nil, fmt.Errorf("schema '%s': %w", name, os.ErrNotExist)
}

func (s *Database) set() Set {
	if s.current != nil {
		return s.current.set
	}

	return s.loaded.set
}

// Migrated stores that the database has the tables of the loaded schemas. An error means
// that they are not stored. If a change cannot be marked as applied, it is tried again in
// the background: its tables exist, so there is no way back.
func (s *Database) Migrated(ctx context.Context, client db.Client) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.table = tableOf(client)
	if s.change != nil && s.change.state == StatePending {
		s.current = s.loaded
		s.finish(ctx, utils.If(s.change.abandoned, StateFailed, StateApplied))
	} else if s.loaded.version == 0 {
		if err := s.storeFiles(ctx, client); err != nil {
			return err
		}
	} else if err := s.table.describe(ctx, s.loaded.version, s.options); err != nil {
		s.options.Logger.Warn(fmt.Sprintf("schemas: the version of the app cannot be stored: %v", err))
	}
	s.current = s.loaded

	if err := s.table.prune(ctx, s.options.KeepVersions); err != nil {
		s.options.Logger.Warn(fmt.Sprintf("schemas: old versions cannot be deleted: %v", err))
	}

	return nil
}

// newRow returns the row for the version after the base. The key only refuses two changes
// at the same time, but not one that is based on older schemas.
func (s *Database) newRow(ctx context.Context, set Set, source string, base int64) (*fs.SchemaVersion, error) {
	row, err := newRow(ctx, s.table, set, s.options)
	if err != nil {
		return nil, err
	}
	if row.Version != base+1 {
		return nil, conflict()
	}
	row.Source, row.Owner = source, s.owner

	return row, nil
}

func newRow(ctx context.Context, table *table, set Set, options Options) (*fs.SchemaVersion, error) {
	text, err := set.encode()
	if err != nil {
		return nil, err
	}
	if len(text) > MaxSize {
		return nil, fserrors.BadRequest(
			"the schemas have %d bytes together, the limit for the database is %d", len(text), MaxSize,
		)
	}

	last, err := table.last(ctx)
	if err != nil {
		return nil, err
	}
	now, err := table.now(ctx)
	if err != nil {
		return nil, err
	}

	row := &fs.SchemaVersion{
		Version: 1, State: StatePending, Schemas: text, Checksum: checksum(text), Changes: "{}",
		SystemChecksum: options.SystemChecksum, AppVersion: options.AppVersion, CreatedAt: now,
	}
	if last != nil {
		row.Version = last.Version + 1
	}

	return row, nil
}

// Close ends the work in the background. A change that is not finished can be completed by
// the next process at once.
func (s *Database) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.change == nil {
		return
	}
	if s.change.state != StatePending && s.tryFinish(context.Background()) {
		return
	}
	s.change.stop()
	if _, err := s.table.change(context.Background(), s.change.version, s.owner, map[string]any{"lease_until": 0}); err != nil {
		s.options.Logger.Warn(fmt.Sprintf("schemas: version %d is still reserved for this process: %v", s.change.version, err))
	}
	s.change = nil
}

// Version returns the number of the current version. It is 0 until Migrated has stored the
// schemas of the files.
func (s *Database) Version() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.current == nil {
		return 0
	}

	return s.current.version
}

// SystemChecksum returns the checksum of the schemas in the code. It is empty if they are
// not valid, which the builder reports.
func SystemChecksum(systemSchemas ...any) string {
	schemas := map[string]*schema.Schema{}
	for _, systemSchema := range systemSchemas {
		s, err := schema.CreateSchema(systemSchema)
		if err != nil {
			return ""
		}
		schemas[s.Name] = s
	}
	text, err := json.Marshal(schemas)
	if err != nil {
		return ""
	}

	return checksum(string(text))
}

const (
	leaseTime     = 15 * time.Second
	leaseInterval = 5 * time.Second
	// takeOverTime is how long a start waits for another process that changes the schemas.
	takeOverTime = 30 * time.Second
	takeOverStep = 500 * time.Millisecond
)
