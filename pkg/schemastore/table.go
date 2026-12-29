package schemastore

import (
	"context"
	stdsql "database/sql"
	"errors"
	"fmt"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
)

// The states of a version.
const (
	StatePending = "pending"
	StateApplied = "applied"
	StateFailed  = "failed"
)

// The sources of a version.
const (
	SourceFiles  = "files"  // a copy, the files are the current schemas
	SourceImport = "import" // the files at the first start with the database as the store
	SourceAPI    = "api"
	SourceCLI    = "cli"
)

const statementTimeout = 15 * time.Second

// table has the statements for the versions. They use the connections directly: hooks, the
// audit log and the log of the queries are for content.
type table struct {
	db      *stdsql.DB
	dialect string
}

// tableOf returns nil if the client has no connections of its own.
func tableOf(client db.Client) *table {
	if client == nil || client.DB() == nil {
		return nil
	}

	return &table{db: client.DB(), dialect: client.Dialect()}
}

// createdBy returns what the last migration of the client has added.
func createdBy(client db.Client) []string {
	if creator, ok := client.(interface{ Created() []string }); ok {
		return creator.Created()
	}

	return nil
}

// tableExists returns false for a client that cannot tell.
func tableExists(ctx context.Context, client db.Client) (bool, error) {
	inspector, ok := client.(interface {
		HasTable(ctx context.Context, name string) (bool, error)
	})
	if !ok || tableOf(client) == nil {
		return false, nil
	}

	return inspector.HasTable(ctx, fs.SchemaVersionTable)
}

// limited returns a context that does not end with the request, because the answer to a
// statement that has changed something must not be lost.
func limited(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), statementTimeout)
}

func (t *table) exec(ctx context.Context, builder sql.Querier) (affected int64, err error) {
	ctx, cancel := limited(ctx)
	defer cancel()
	query, args := builder.Query()
	result, err := t.db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}

	return result.RowsAffected()
}

func (t *table) scan(ctx context.Context, builder sql.Querier, values ...any) error {
	ctx, cancel := limited(ctx)
	defer cancel()
	query, args := builder.Query()

	return t.db.QueryRowContext(ctx, query, args...).Scan(values...)
}

// version is a row without the schemas, whose size is not known before.
type version struct {
	fs.SchemaVersion

	size int64
}

func (t *table) builder() *sql.DialectBuilder { return sql.Dialect(t.dialect) }

// find returns the highest version for which the predicate is true, or nil.
func (t *table) find(ctx context.Context, predicate *sql.Predicate) (*version, error) {
	size := map[string]string{
		dialect.SQLite:   "LENGTH(CAST(`schemas` AS BLOB))",
		dialect.MySQL:    "LENGTH(`schemas`)",
		dialect.Postgres: `OCTET_LENGTH("schemas")`,
	}[t.dialect]
	v := &version{}
	err := t.scan(ctx, t.builder().
		Select("version", "state", "checksum", "changes", "system_checksum", "app_version", "source",
			"created_by", "owner", "lease_until", "error", "created_at", "applied_at").
		AppendSelectExpr(sql.Expr(size)).
		From(t.builder().Table(fs.SchemaVersionTable)).
		Where(predicate).OrderBy(sql.Desc("version")).Limit(1),
		&v.Version, &v.State, &v.Checksum, &v.Changes, &v.SystemChecksum, &v.AppVersion, &v.Source,
		&v.CreatedBy, &v.Owner, &v.LeaseUntil, &v.Error, &v.CreatedAt, &v.AppliedAt, &v.size,
	)
	if errors.Is(err, stdsql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the table %s: %w", fs.SchemaVersionTable, err)
	}

	return v, nil
}

func (t *table) current(ctx context.Context) (*version, error) {
	return t.find(ctx, sql.EQ("state", StateApplied))
}

func (t *table) previous(ctx context.Context, number int64) (*version, error) {
	return t.find(ctx, sql.And(sql.EQ("state", StateApplied), sql.LT("version", number)))
}

func (t *table) last(ctx context.Context) (*version, error) {
	return t.find(ctx, sql.GT("version", 0))
}

// ends returns the last version of any state and the current one. Both can be nil.
func (t *table) ends(ctx context.Context) (last, current *version, err error) {
	if last, err = t.last(ctx); err != nil || last == nil || last.State == StateApplied {
		return last, last, err
	}
	current, err = t.current(ctx)

	return last, current, err
}

func (t *table) get(ctx context.Context, number int64) (*version, error) {
	return t.find(ctx, sql.EQ("version", number))
}

// BadVersionError is the error for a stored version that cannot be used.
type BadVersionError struct {
	Version  int64
	Previous int64 // the version before, 0 if there is none
	Err      error
}

func (e *BadVersionError) Error() string {
	return fmt.Sprintf("version %d of the schemas in the table %s cannot be used: %v", e.Version, fs.SchemaVersionTable, e.Err)
}

func (e *BadVersionError) Unwrap() error { return e.Err }

// schemas returns the schemas of a version.
func (t *table) schemas(ctx context.Context, v *version) (Set, error) {
	if v.size > MaxSize {
		return nil, &BadVersionError{Version: v.Version, Err: fmt.Errorf("it has %d bytes, the limit is %d", v.size, MaxSize)}
	}

	text := ""
	if err := t.scan(ctx, t.builder().Select("schemas").From(t.builder().Table(fs.SchemaVersionTable)).
		Where(sql.EQ("version", v.Version)), &text); err != nil {
		return nil, fmt.Errorf("reading the table %s: %w", fs.SchemaVersionTable, err)
	}
	if checksum(text) != v.Checksum {
		return nil, &BadVersionError{Version: v.Version, Err: errors.New("its checksum is wrong, so it is damaged or was changed by hand")}
	}

	set, err := decode(text)
	if err != nil {
		return nil, &BadVersionError{Version: v.Version, Err: err}
	}

	return set, nil
}

// now returns the time of the clock that all processes share.
func (t *table) now(ctx context.Context) (now int64, err error) {
	ctx, cancel := limited(ctx)
	defer cancel()
	err = t.db.QueryRowContext(ctx, map[string]string{
		dialect.SQLite:   "SELECT CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER)",
		dialect.MySQL:    "SELECT CAST(UNIX_TIMESTAMP(NOW(3)) * 1000 AS SIGNED)",
		dialect.Postgres: "SELECT CAST(EXTRACT(EPOCH FROM clock_timestamp()) * 1000 AS BIGINT)",
	}[t.dialect]).Scan(&now)

	return now, err
}

// errTaken is the error if another process has stored the version.
var errTaken = errors.New("another process has stored this version of the schemas")

// insert stores a version. The key decides if two processes do it at the same time.
func (t *table) insert(ctx context.Context, v *fs.SchemaVersion) error {
	_, err := t.exec(ctx, t.builder().Insert(fs.SchemaVersionTable).
		Columns("version", "state", "schemas", "checksum", "changes", "system_checksum", "app_version", "source",
			"created_by", "owner", "lease_until", "error", "created_at", "applied_at").
		Values(v.Version, v.State, v.Schemas, v.Checksum, v.Changes, v.SystemChecksum, v.AppVersion, v.Source,
			v.CreatedBy, v.Owner, v.LeaseUntil, v.Error, v.CreatedAt, v.AppliedAt))
	if err == nil {
		return nil
	}

	// The databases have different errors for a key that exists. The answer to a
	// successful statement can also be lost.
	stored, e := t.get(ctx, v.Version)
	switch {
	case e != nil || stored == nil:
		return fmt.Errorf("writing the table %s: %w", fs.SchemaVersionTable, err)
	case stored.Owner != v.Owner:
		return errTaken
	}

	return nil
}

// change updates a version that belongs to the owner. It returns false if it does not.
func (t *table) change(ctx context.Context, number int64, owner string, values map[string]any) (bool, error) {
	update := t.builder().Update(fs.SchemaVersionTable).
		Where(sql.And(sql.EQ("version", number), sql.EQ("owner", owner), sql.EQ("state", StatePending)))
	for column, value := range values {
		update.Set(column, value)
	}
	affected, err := t.exec(ctx, update)

	return affected > 0, err
}

// describe stores which app has migrated the tables, because a new one has other schemas
// in its code.
func (t *table) describe(ctx context.Context, number int64, options Options) error {
	_, err := t.exec(ctx, t.builder().Update(fs.SchemaVersionTable).
		Set("system_checksum", options.SystemChecksum).Set("app_version", options.AppVersion).
		Where(sql.And(sql.EQ("version", number), sql.Or(
			sql.NEQ("system_checksum", options.SystemChecksum), sql.NEQ("app_version", options.AppVersion),
		))))

	return err
}

// claim takes a pending version whose process has stopped.
func (t *table) claim(ctx context.Context, number, now, until int64, owner string) (bool, error) {
	affected, err := t.exec(ctx, t.builder().Update(fs.SchemaVersionTable).
		Set("owner", owner).Set("lease_until", until).
		Where(sql.And(sql.EQ("version", number), sql.EQ("state", StatePending), sql.LT("lease_until", now))))

	return affected > 0, err
}

// prune deletes old versions. The number counts the ones that were applied.
func (t *table) prune(ctx context.Context, keep int) error {
	first := int64(0)
	err := t.scan(ctx, t.builder().Select("version").From(t.builder().Table(fs.SchemaVersionTable)).
		Where(sql.EQ("state", StateApplied)).OrderBy(sql.Desc("version")).Limit(1).Offset(keep-1), &first)
	if errors.Is(err, stdsql.ErrNoRows) {
		return nil
	}
	if err == nil {
		_, err = t.exec(ctx, t.builder().Delete(fs.SchemaVersionTable).Where(sql.LT("version", first)))
	}

	return err
}
