package entdbadapter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"time"

	"entgo.io/ent/dialect"
	dialectSql "entgo.io/ent/dialect/sql"
	entSchema "entgo.io/ent/dialect/sql/schema"
	"entgo.io/ent/dialect/sql/sqlgraph"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
)

const (
	defaultMaxOpenConns    = 25
	defaultSQLiteIdleConns = 10 // opening a connection reads the whole schema of the database
	defaultConnMaxIdleTime = 5 * time.Minute
)

// NewClient creates a new ent client
func NewClient(config *db.Config, schemaBuilder *schema.Builder) (_ db.Client, err error) {
	return NewEntClient(config, schemaBuilder)
}

// NewTestClient creates a new ent client with sqlite memory
func NewTestClient(
	migrationDir string,
	schemaBuilder *schema.Builder,
	hookFns ...func() *db.Hooks,
) (_ db.Client, err error) {
	hookFns = append(hookFns, func() *db.Hooks {
		return &db.Hooks{}
	})
	return NewClient(&db.Config{
		Driver:       "sqlite",
		Name:         ":memory:_" + utils.RandomString(10),
		MigrationDir: migrationDir,
		LogQueries:   false,
		Hooks:        hookFns[0],
	}, schemaBuilder)
}

// NewEntClient creates a new ent client
func NewEntClient(
	config *db.Config,
	schemaBuilder *schema.Builder,
	useEntDrivers ...*dialectSql.Driver,
) (db.Client, error) {
	adapter, err := connect(config, schemaBuilder, useEntDrivers...)
	if err != nil {
		return nil, err
	}
	if config.Driver == "sqlmock" {
		return adapter, nil
	}

	// Handle migration based on mode
	// - MigrationMode="manual": skip auto-migration, user runs CLI commands
	// - MigrationMode="auto" or "": apply migrations automatically (default)
	shouldMigrate := config.MigrationMode != "manual"

	if shouldMigrate {
		if err := adapter.Migrate(context.Background(), nil, config.DisableForeignKeys); err != nil {
			_ = adapter.sqldb.Close()
			return nil, err
		}
	} else {
		adapter.warnMissingChanges(context.Background())
	}

	return adapter, nil
}

// Connect returns a client that does not migrate the database, whatever its migration mode
// is. It is for reading what decides about the schemas: Reload returns the client for them.
func Connect(config *db.Config, schemaBuilder *schema.Builder) (db.Client, error) {
	adapter, err := connect(config, schemaBuilder)
	if err != nil {
		return nil, err
	}

	return adapter, nil
}

func connect(
	config *db.Config,
	schemaBuilder *schema.Builder,
	useEntDrivers ...*dialectSql.Driver,
) (_ *Adapter, err error) {
	var (
		db            *sql.DB
		entDialect    string
		sqlDriver     *dialectSql.Driver
		dialectDriver dialect.Driver
	)

	if schemaBuilder == nil {
		return nil, errors.New("schema builder is required")
	}

	driverName := goSqlDriverNameMap[config.Driver]
	if driverName == "" {
		driverName = config.Driver
	}

	schemaVersion := &atomic.Int64{}
	switch driverName {
	case "pgx":
		db, err = openPgx(CreateDBDSN(config), schemaVersion)
	case "mysql":
		db, err = openMySQL(config)
	case "sqlite3":
		db, err = openSQLite(config)
	default:
		db, err = sql.Open(driverName, CreateDBDSN(config))
	}
	if err != nil {
		return nil, err
	}

	defer func() {
		if err != nil {
			_ = db.Close()
		}
	}()

	configurePool(db, config, driverName)

	if len(useEntDrivers) > 0 && useEntDrivers[0] != nil {
		sqlDriver = useEntDrivers[0]
	}

	if sqlDriver == nil {
		if entDialect, err = GetEntDialect(config); err != nil {
			return nil, fmt.Errorf("unsupported driver: %v", config.Driver)
		}
		sqlDriver = dialectSql.OpenDB(entDialect, db)
	}

	dialectDriver = sqlDriver
	adapter, err := NewDBAdapter(config, schemaBuilder)
	if err != nil {
		return nil, err
	}

	entAdapter, ok := adapter.(*Adapter)
	if !ok {
		return nil, errors.New("invalid adapter")
	}
	entAdapter.schemaVersion = schemaVersion

	if config.LogQueries {
		dialectDriver = dialect.DebugWithContext(sqlDriver, CreateDebugFN(config))
	}

	entAdapter.SetSQLDB(db)
	entAdapter.SetDriver(dialectDriver)
	if err := entAdapter.checkRestore(); err != nil {
		return nil, err
	}

	return entAdapter, nil
}

// configurePool applies the limits of the config. A server has a limited number
// of connections, so there are defaults for it. SQLite only gets explicit limits:
// a database in memory is lost when its last connection is closed.
func configurePool(sqldb *sql.DB, config *db.Config, driverName string) {
	maxOpen, maxIdle := config.MaxOpenConns, config.MaxIdleConns
	maxIdleTime := time.Duration(config.ConnMaxIdleTime) * time.Second

	if driverName == "mysql" || driverName == "pgx" {
		if maxOpen == 0 {
			maxOpen = defaultMaxOpenConns
		}
		if maxIdleTime == 0 {
			maxIdleTime = defaultConnMaxIdleTime
		}
		if maxIdle == 0 {
			// Opening a connection for almost every query is slow.
			maxIdle = max(maxOpen, defaultMaxOpenConns)
		}
	}

	if maxIdle == 0 && maxOpen > 0 {
		maxIdle = maxOpen
	}

	if maxIdle == 0 && driverName == "sqlite3" {
		maxIdle = defaultSQLiteIdleConns
	}

	if maxOpen != 0 {
		sqldb.SetMaxOpenConns(maxOpen)
	}
	if maxIdle != 0 {
		sqldb.SetMaxIdleConns(maxIdle)
	}
	if maxIdleTime != 0 {
		sqldb.SetConnMaxIdleTime(maxIdleTime)
	}
	if config.ConnMaxLifetime != 0 {
		sqldb.SetConnMaxLifetime(time.Duration(config.ConnMaxLifetime) * time.Second)
	}
}

// Reload returns a client for the new schemas and migrates the database to them.
//
// Both clients use the same connections, so requests that still have the old one
// are not interrupted. The new client owns the connections: closing the old one
// does nothing. If Reload fails, the old client stays as it is.
//
// The database is always migrated once, with the changes. enableMigrations has
// no effect.
func (d *Adapter) Reload(
	ctx context.Context,
	newSchemaBuilder *schema.Builder,
	changes *db.Changes,
	disableForeignKeys bool,
	_ ...bool,
) (_ db.Client, err error) {
	if d.driver == nil {
		return nil, errors.New("the client is not connected")
	}

	newClient, err := NewDBAdapter(d.config.Clone(), newSchemaBuilder)
	if err != nil {
		return nil, err
	}

	newAdapter, ok := newClient.(*Adapter)
	if !ok {
		return nil, fmt.Errorf("invalid adapter, want *Adapter, got %T", newClient)
	}

	newAdapter.SetSQLDB(d.sqldb)
	newAdapter.SetDriver(d.driver)
	newAdapter.schemaVersion = d.schemaVersion

	if err = newAdapter.Migrate(ctx, changes, disableForeignKeys); err != nil {
		return nil, err
	}

	d.schemaVersion.Add(1)
	d.replaced.Store(true)

	return newAdapter, nil
}

func NewDBAdapter(
	config *db.Config,
	schemaBuilder *schema.Builder,
) (db.Client, error) {
	a := &Adapter{
		driver:        nil,
		sqldb:         nil,
		config:        config,
		migrationDir:  config.MigrationDir,
		schemaBuilder: schemaBuilder,
		schemaVersion: &atomic.Int64{},
		models:        make([]*Model, 0),
		tables:        make([]*entSchema.Table, 0),
		edgeSpec:      make(map[string]sqlgraph.EdgeSpec),
		typesModels:   make(map[reflect.Type]*Model),

		sharedJunctions: make(map[string][]*Model),
	}

	if err := a.init(); err != nil {
		return nil, err
	}

	for _, s := range schemaBuilder.Schemas() {
		if s == nil || s.SystemSchema == nil {
			continue
		}

		typeModel, err := a.model(s.Name)
		if err != nil {
			return nil, err
		}

		a.typesModels[s.RType] = typeModel
	}

	return a, nil
}
