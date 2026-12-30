package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"slices"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/schema"
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"

	_ "github.com/ncruces/go-sqlite3/driver"
)

// SupportDrivers returns list of supported drivers.
var SupportDrivers = []string{"mysql", "pgx", "sqlite"}

// PreDBQuery is a hook that is called before a database query is executed.
type PreDBQuery = func(
	ctx context.Context,
	option *QueryOption,
) error

// PostDBQuery is a hook that is called after a database query is executed.
type PostDBQuery = func(
	ctx context.Context,
	option *QueryOption,
	entities []*entity.Entity,
) ([]*entity.Entity, error)

// PreDBExec is a hook that is called before a database exec is executed.
type PreDBExec = func(
	ctx context.Context,
	option *QueryOption,
) error

// PostDBExec is a hook that is called after a database exec is executed.
type PostDBExec = func(
	ctx context.Context,
	option *QueryOption,
	result sql.Result,
) error

// PreDBCreate is a hook that is called before a database create is executed.
type PreDBCreate = func(
	ctx context.Context,
	schema *schema.Schema,
	createData *entity.Entity,
) error

// PostDBCreate is a hook that is called after a database create is executed.
type PostDBCreate = func(
	ctx context.Context,
	schema *schema.Schema,
	dataCreate *entity.Entity,
	id any,
) error

// PreDBUpdate is a hook that is called before a database update is executed.
type PreDBUpdate = func(
	ctx context.Context,
	schema *schema.Schema,
	predicates *[]*Predicate,
	updateData *entity.Entity,
) error

// PostDBUpdate is a hook that is called after a database update is executed.
type PostDBUpdate = func(
	ctx context.Context,
	schema *schema.Schema,
	predicates *[]*Predicate,
	updateData *entity.Entity,
	originalEntities []*entity.Entity,
	affected int,
) error

// PreDBDelete is a hook that is called before a database delete is executed.
type PreDBDelete = func(
	ctx context.Context,
	schema *schema.Schema,
	predicates *[]*Predicate,
) error

// PostDBDelete is a hook that is called after a database delete is executed.
type PostDBDelete = func(
	ctx context.Context,
	schema *schema.Schema,
	predicates *[]*Predicate,
	originalEntities []*entity.Entity,
	affected int,
) error

type Hooks struct {
	PreDBQuery   []PreDBQuery
	PostDBQuery  []PostDBQuery
	PreDBExec    []PreDBExec
	PostDBExec   []PostDBExec
	PreDBCreate  []PreDBCreate
	PostDBCreate []PostDBCreate
	PreDBUpdate  []PreDBUpdate
	PostDBUpdate []PostDBUpdate
	PreDBDelete  []PreDBDelete
	PostDBDelete []PostDBDelete

	// Recorders store something in the transaction of a mutation.
	Recorders []MutationRecorder
	// Preparers also need the stored records before an update or a delete.
	Preparers []MutationPreparer
}

func (h *Hooks) Clone() *Hooks {
	return &Hooks{
		PostDBQuery:  append([]PostDBQuery{}, h.PostDBQuery...),
		PostDBCreate: append([]PostDBCreate{}, h.PostDBCreate...),
		PostDBUpdate: append([]PostDBUpdate{}, h.PostDBUpdate...),
		PostDBDelete: append([]PostDBDelete{}, h.PostDBDelete...),
		PreDBQuery:   append([]PreDBQuery{}, h.PreDBQuery...),
		PreDBCreate:  append([]PreDBCreate{}, h.PreDBCreate...),
		PreDBUpdate:  append([]PreDBUpdate{}, h.PreDBUpdate...),
		PreDBDelete:  append([]PreDBDelete{}, h.PreDBDelete...),
		PreDBExec:    slices.Clone(h.PreDBExec),
		PostDBExec:   slices.Clone(h.PostDBExec),
		Recorders:    slices.Clone(h.Recorders),
		Preparers:    slices.Clone(h.Preparers),
	}
}

// ManagedObjectsTable records what the migrations created, so that later ones do not
// change what was made by hand.
const ManagedObjectsTable = "fastschema_managed_objects"

type RenameItem struct {
	Type            string `json:"type"` // "column" or "table"
	From            string `json:"from"`
	To              string `json:"to"`
	IsJunctionTable bool   `json:"is_junction_table,omitempty"` // use in rename table: If the table is a junction table
	SchemaName      string `json:"schema,omitempty"`            // use in rename column: The schema name of the column
	SchemaNamespace string `json:"schema_namespace,omitempty"`  // use in rename column: The schema name of the column
}

type Changes struct {
	RenameTables []*RenameItem
	RenameFields []*RenameItem
	// RemovedJunctions are the junction tables of removed relations. They are renamed,
	// so that a new relation with the same name does not get the old links.
	RemovedJunctions []string
	// RemovedColumns are the columns that lose their field in this change. They stay, but they
	// become nullable, because nothing writes to them anymore. If a column is renamed to one of
	// them, that one gets another name first. It can also be left over from an earlier change.
	RemovedColumns []*RenameItem
	// Earlier is what a migration has left that did not end. This one completes these
	// changes, or it first goes back to the names from before if Undo is set.
	Earlier RenameState
	Undo    bool
	// Renames is told what happens to the renames of the migration. Without it, a migration
	// that fails undoes its renames itself, and writes them to the log if it cannot.
	Renames RenameLog
}

// RenameState is what is known about the renames of a migration.
type RenameState struct {
	// Planned are the renames in the order of the migration. Because some of them can be done,
	// they are known before the first one.
	Planned []*RenameItem `json:"planned,omitempty"`
	// Renamed says that all of them are done. It is only set while the database really has the
	// new names: if columns have exchanged their names, nothing else shows it. So it is set
	// after the last rename, and taken back before the first one is undone. If that cannot be
	// stored, the renames stay.
	Renamed bool `json:"renamed,omitempty"`
}

// RenameLog keeps the state of the renames until the migration has ended. If the migration
// fails, the next one gets it as the earlier state and undoes the renames.
type RenameLog interface {
	// Before stores the state that is true from the next statement on. That must not be
	// executed after an error.
	Before(state RenameState) error
	// After stores the state that the last statement has reached. The next migration of this
	// process gets it also after an error.
	After(state RenameState) error
}

type Config struct {
	Driver             string        `json:"driver"`
	Name               string        `json:"name"`
	Host               string        `json:"host"`
	Port               string        `json:"port"`
	User               string        `json:"user"`
	Pass               string        `json:"pass"`
	Logger             logger.Logger `json:"-"`
	LogQueries         bool          `json:"log_queries"`
	MigrationDir       string        `json:"migration_dir"`
	MigrationMode      string        `json:"migration_mode"` // "auto" or "manual"
	DisableForeignKeys bool          `json:"disable_foreign_keys"`
	UseSoftDeletes     bool          `json:"use_soft_deletes"`
	Hooks              func() *Hooks `json:"-"`

	// SSLMode is the sslmode of PostgreSQL: disable (the default), allow, prefer,
	// require, verify-ca or verify-full. MySQL connections support all of them
	// except verify-ca. The certificate authority for PostgreSQL can be set with
	// the environment variable PGSSLROOTCERT.
	SSLMode string `json:"ssl_mode"`

	// SQLiteJournalMode is the journal mode of a SQLite file: wal (the default),
	// delete, truncate or persist. With wal, queries do not wait for writes, but the
	// file must not be on a network file system. While the app is running, a part of
	// the content is in a second file whose name ends with "-wal".
	SQLiteJournalMode string `json:"sqlite_journal_mode"`

	// SQLiteCacheSize is how many megabytes of a SQLite database each connection can
	// keep in memory. 0 means the default of SQLite, which is 2. More makes lists
	// faster that read much of a big file.
	SQLiteCacheSize int `json:"sqlite_cache_size"`

	// SQLiteOnlyMainFile refuses the statements that open or write another file than
	// the one of the database: ATTACH and VACUUM. It is on if the files of plugins are
	// restricted.
	SQLiteOnlyMainFile bool `json:"-"`

	// WithoutMigrationFiles makes a migration write no files and no record of itself.
	WithoutMigrationFiles bool `json:"-"`

	// MigrationDropUnmanaged makes the tables of the schemas exactly like the
	// schemas: indexes, foreign keys and checks that are not declared are dropped,
	// and other column types are changed back. By default, a migration only does
	// so for what an earlier migration created, and logs what it leaves.
	MigrationDropUnmanaged bool `json:"migration_drop_unmanaged"`

	// MaxOpenConns limits the connections of this instance. Further queries wait
	// for a free one. 0 means 25 for MySQL and PostgreSQL and no limit for SQLite,
	// a negative value means no limit.
	//
	// Code that holds a transaction must not wait for another connection, or
	// transactions that use up the pool block each other. In hooks, use
	// TxFromContext.
	MaxOpenConns int `json:"max_open_conns"`

	// MaxIdleConns limits the unused connections that are kept. 0 means as many
	// as may be open, a negative value means none.
	MaxIdleConns int `json:"max_idle_conns"`

	// ConnMaxIdleTime closes connections that are unused for this many seconds.
	// 0 means 300, a negative value means never.
	ConnMaxIdleTime int `json:"conn_max_idle_time"`

	// ConnMaxLifetime closes connections after this many seconds. 0 means never.
	ConnMaxLifetime int `json:"conn_max_lifetime"`
}

func (c *Config) Clone() *Config {
	return &Config{
		Driver:                 c.Driver,
		Name:                   c.Name,
		Host:                   c.Host,
		Port:                   c.Port,
		User:                   c.User,
		Pass:                   c.Pass,
		Logger:                 c.Logger,
		LogQueries:             c.LogQueries,
		MigrationDir:           c.MigrationDir,
		MigrationMode:          c.MigrationMode,
		DisableForeignKeys:     c.DisableForeignKeys,
		UseSoftDeletes:         c.UseSoftDeletes,
		Hooks:                  c.Hooks,
		SSLMode:                c.SSLMode,
		SQLiteJournalMode:      c.SQLiteJournalMode,
		SQLiteCacheSize:        c.SQLiteCacheSize,
		SQLiteOnlyMainFile:     c.SQLiteOnlyMainFile,
		WithoutMigrationFiles:  c.WithoutMigrationFiles,
		MigrationDropUnmanaged: c.MigrationDropUnmanaged,
		MaxOpenConns:           c.MaxOpenConns,
		MaxIdleConns:           c.MaxIdleConns,
		ConnMaxIdleTime:        c.ConnMaxIdleTime,
		ConnMaxLifetime:        c.ConnMaxLifetime,
	}
}

type Client interface {
	Dialect() string
	// Exec executes a query that does not return records. For example, in SQL, INSERT or UPDATE.
	// It return a sql.Result and an error if any.
	Exec(ctx context.Context, query string, args ...any) (sql.Result, error)
	// Query executes a query that returns rows, typically a SELECT in SQL.
	// It return a slice of *entity.Entity and an error if any.
	Query(ctx context.Context, query string, args ...any) ([]*entity.Entity, error)
	Rollback() error
	Commit() error
	Tx(ctx context.Context) (Client, error)
	IsTx() bool

	// Model return the model from given name.
	//
	//	Support finding model from name or types
	//	If the input model is a string, it will use the name to find the model
	//	Others, it will use the types of the input to find the model
	//
	//	entities: The entities that the model will be created from
	//  entities can be one of the following types:
	//		- []*entity.Entity: The first entity will be used to create the model
	//		- [][]byte: The first byte slice will be used to create the model by unmarshalling it
	Model(model any) (Model, error)
	Close() error
	SchemaBuilder() *schema.Builder
	Reload(
		ctx context.Context,
		newSchemaBuilder *schema.Builder,
		migration *Changes,
		disableForeignKeys bool,
		enableMigrations ...bool,
	) (Client, error)
	DB() *sql.DB
	Config() *Config
	Hooks() *Hooks

	// GenerateMigrationFiles compares current database state with schema and generates migration SQL
	GenerateMigrationFiles(ctx context.Context, name string) error
}

type Model interface {
	Query(predicates ...*Predicate) Querier
	Mutation() Mutator
	Schema() *schema.Schema
	CreateFromJSON(ctx context.Context, json string) (id any, err error)
	Create(ctx context.Context, e *entity.Entity) (id any, err error)
	SetClient(client Client) Model
	Clone() Model
}

// QueryOption is a struct that contains query options
//
//	Column and Unique are used for count query.
type QueryOption struct {
	Schema     *schema.Schema `json:"schema"`
	Limit      uint           `json:"limit"`
	Offset     uint           `json:"offset"`
	Columns    *[]string      `json:"columns"`
	Order      []string       `json:"order"`
	Predicates *[]*Predicate  `json:"predicates"`
	Query      string         `json:"query"`
	Args       any            `json:"args"`
	// For count query
	Column string `json:"column"`
	Unique bool   `json:"unique"`
}

type Querier interface {
	// Find with soft-deleted records.
	WithTrashed() Querier
	// Find only soft-deleted records.
	OnlyTrashed() Querier
	Where(predicates ...*Predicate) Querier
	Limit(limit uint) Querier
	Offset(offset uint) Querier
	Select(columns ...string) Querier
	Order(order ...string) Querier
	// WithRelationOptions sets options for loading relation records.
	// This allows limiting, offsetting, sorting, filtering, and selecting
	// specific fields when loading relation records per entity.
	WithRelationOptions(options RelationOptions) Querier
	Count(ctx context.Context, options ...*QueryOption) (int, error)
	Get(ctx context.Context) ([]*entity.Entity, error)
	First(ctx context.Context) (*entity.Entity, error)
	Only(ctx context.Context) (*entity.Entity, error)
	Options() *QueryOption
}

type Mutator interface {
	Where(predicates ...*Predicate) Mutator
	GetRelationEntityIDs(fieldName string, fieldValue any) ([]driver.Value, error)
	Create(ctx context.Context, e *entity.Entity) (id any, err error)
	Update(ctx context.Context, e *entity.Entity) (affected int, err error)
	Delete(ctx context.Context) (affected int, err error)
}
