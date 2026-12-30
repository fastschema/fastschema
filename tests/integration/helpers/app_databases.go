package helpers

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// EmptyDatabase returns a database that no other test has, and removes it after the test.
func EmptyDatabase(t *testing.T, server DBConfig) db.Config {
	t.Helper()
	config, err := createDatabase(server, "")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, dropDatabase(config)) })
	return config
}

// appDatabase is a database with the tables of an app, as its first start leaves them.
type appDatabase struct {
	config    db.Config
	tables    []string
	structure string
}

// appServer has the databases of a server. The template is made by the migration, and the
// others are copies of it. No test uses the template.
type appServer struct {
	template func() (*appDatabase, error)

	mu   sync.Mutex
	free []*appDatabase
}

var appServers sync.Map // by the name of the server

// AppDatabase returns a database that has the tables of the system schemas, without records.
// MySQL needs seconds to create them, which is most of the time of a short test. So the next
// test gets the same database, without the records and tables of this one. A database that is
// not the same as at the beginning is not used again.
//
// The package needs a TestMain with Run, which removes these databases.
func AppDatabase(t *testing.T, server DBConfig) db.Config {
	t.Helper()
	found, _ := appServers.LoadOrStore(server.Name, &appServer{
		template: sync.OnceValues(func() (*appDatabase, error) { return createTemplate(server) }),
	})
	databases := found.(*appServer)
	d := databases.take()
	if d == nil {
		template, err := databases.template()
		require.NoError(t, err)
		d, err = template.copy(server)
		require.NoError(t, err)
	}

	t.Cleanup(func() {
		err := error(nil)
		if !t.Failed() {
			err = d.reset()
		}
		if t.Failed() || err != nil {
			t.Logf("the database %s is not used again: %v", d.config.Name, err)
			require.NoError(t, dropDatabase(d.config))
			return
		}
		databases.mu.Lock()
		defer databases.mu.Unlock()
		databases.free = append(databases.free, d)
	})
	return d.config
}

func (s *appServer) take() *appDatabase {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.free) == 0 {
		return nil
	}
	d := s.free[len(s.free)-1]
	s.free = s.free[:len(s.free)-1]
	return d
}

func dropAppDatabases() {
	drops := sync.WaitGroup{}
	appServers.Range(func(_, value any) bool {
		databases := value.(*appServer).free
		if template, err := value.(*appServer).template(); err == nil {
			databases = append(databases, template)
		}
		for _, d := range databases {
			drops.Go(func() {
				if err := dropDatabase(d.config); err != nil {
					fmt.Println(err)
				}
			})
		}
		return true
	})
	drops.Wait()
}

func createTemplate(server DBConfig) (*appDatabase, error) {
	config, err := createDatabase(server, "")
	if err != nil {
		return nil, err
	}
	d := &appDatabase{config: config}
	dir, err := os.MkdirTemp("", "fastschema")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	config.MigrationDir, config.Logger = dir, logger.CreateMockLogger(true)
	client, err := entdbadapter.NewEntClient(&config, utils.Must(schema.NewBuilderFromSchemas("", nil, fs.SystemSchemaTypes...)))
	if err != nil {
		return nil, err
	}
	if err := client.Close(); err != nil {
		return nil, err
	}

	return d, onDatabase(d.config, func(conn *sql.Conn) (err error) {
		if d.tables, err = d.list(conn, "BASE TABLE"); err == nil {
			d.structure, err = d.describe(conn)
		}
		return err
	})
}

// copy returns a new database with the same tables.
func (d *appDatabase) copy(server DBConfig) (*appDatabase, error) {
	created := *d
	var err error
	if d.isPostgres() {
		created.config, err = createDatabase(server, " TEMPLATE "+d.config.Name)
		return &created, err
	}

	if created.config, err = createDatabase(server, ""); err != nil {
		return nil, err
	}
	return &created, onDatabase(created.config, func(conn *sql.Conn) error {
		// Nobody needs these statements in the binary log, and writing it takes most of the time.
		statements := []string{"SET FOREIGN_KEY_CHECKS = 0", "SET sql_log_bin = 0"}
		for _, table := range d.tables {
			name, statement := "", ""
			if err := conn.QueryRowContext(Ctx(), "SHOW CREATE TABLE "+d.config.Name+"."+table).Scan(&name, &statement); err != nil {
				return err
			}
			statements = append(statements, statement)
		}
		statements = append(statements, fmt.Sprintf("INSERT INTO %[1]s (table_name, kind, name, definition) "+
			"SELECT table_name, kind, name, definition FROM %[2]s.%[1]s", db.ManagedObjectsTable, d.config.Name))
		for _, statement := range statements {
			if _, err := conn.ExecContext(Ctx(), statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		structure, err := created.describe(conn)
		if err == nil && structure != d.structure {
			err = fmt.Errorf("the copy of the tables of %s is not the same", server.Name)
		}
		return err
	})
}

// reset removes everything that a test has created. It fails if the tables of the system
// schemas are not the same anymore.
func (d *appDatabase) reset() error {
	if err := disconnect(d.config); err != nil {
		return err
	}
	return onDatabase(d.config, func(conn *sql.Conn) error {
		tables, err := d.list(conn, "BASE TABLE")
		if err != nil {
			return err
		}
		views, err := d.list(conn, "VIEW")
		if err != nil {
			return err
		}
		created := utils.Filter(tables, func(table string) bool { return !slices.Contains(d.tables, table) })

		statements := []string{"SET FOREIGN_KEY_CHECKS = 0", "SET sql_log_bin = 0", "SET lock_wait_timeout = 5"}
		cascade := ""
		if d.isPostgres() {
			statements, cascade = []string{"SET session_replication_role = replica", "SET lock_timeout = '5s'"}, " CASCADE"
		}
		for _, view := range views {
			statements = append(statements, "DROP VIEW IF EXISTS "+d.quote(view)+cascade)
		}
		if len(created) > 0 {
			statements = append(statements, "DROP TABLE "+strings.Join(utils.Map(created, d.quote), ", ")+cascade)
		}
		statements = append(statements, "BEGIN")
		for _, table := range d.tables {
			statement := "DELETE FROM " + d.quote(table)
			if table == db.ManagedObjectsTable {
				statement += " WHERE table_name NOT IN ('" + strings.Join(d.tables, "', '") + "')"
			}
			statements = append(statements, statement)
		}
		for _, statement := range append(statements, "COMMIT") {
			if _, err := conn.ExecContext(Ctx(), statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}

		structure, err := d.describe(conn)
		if err == nil && structure != d.structure {
			err = fmt.Errorf("the tables of %s were changed", d.config.Name)
		}
		return err
	})
}

func (d *appDatabase) isPostgres() bool { return d.config.Driver == "pgx" }

func (d *appDatabase) quote(name string) string {
	if d.isPostgres() {
		return quotePostgresIdent(name)
	}
	return quoteMySQLIdent(name)
}

func (d *appDatabase) list(conn *sql.Conn, kind string) ([]string, error) {
	schema := "DATABASE()"
	if d.isPostgres() {
		schema = "CURRENT_SCHEMA()"
	}
	return texts(conn, "SELECT table_name FROM information_schema.tables WHERE table_schema = "+schema+" AND table_type = '"+kind+"' ORDER BY 1")
}

// describe returns the columns, indexes and foreign keys of all tables, and what the migration
// knows about them.
func (d *appDatabase) describe(conn *sql.Conn) (string, error) {
	queries := []string{
		`SELECT CONCAT_WS(' ', table_name, column_name, column_type, is_nullable, column_default, extra, collation_name)
			FROM information_schema.columns WHERE table_schema = DATABASE() ORDER BY table_name, ordinal_position`,
		`SELECT CONCAT_WS(' ', table_name, index_name, seq_in_index, column_name, non_unique)
			FROM information_schema.statistics WHERE table_schema = DATABASE() ORDER BY 1`,
		`SELECT CONCAT_WS(' ', table_name, constraint_name, column_name, referenced_table_name, referenced_column_name)
			FROM information_schema.key_column_usage WHERE table_schema = DATABASE() ORDER BY 1`,
	}
	if d.isPostgres() {
		queries = []string{
			`SELECT CONCAT_WS(' ', table_name, column_name, udt_name, character_maximum_length, is_nullable, column_default)
				FROM information_schema.columns WHERE table_schema = CURRENT_SCHEMA() ORDER BY table_name, ordinal_position`,
			`SELECT indexdef FROM pg_indexes WHERE schemaname = CURRENT_SCHEMA() ORDER BY 1`,
			`SELECT CONCAT_WS(' ', conrelid::regclass, conname, pg_get_constraintdef(oid))
				FROM pg_constraint WHERE connamespace = CURRENT_SCHEMA()::regnamespace ORDER BY 1`,
		}
	}
	queries = append(queries, "SELECT CONCAT_WS(' ', table_name, kind, name, definition) FROM "+db.ManagedObjectsTable+" ORDER BY 1")
	parts := []string{}
	for _, query := range queries {
		found, err := texts(conn, query)
		if err != nil {
			return "", err
		}
		parts = append(parts, strings.Join(found, "\n"))
	}
	return strings.Join(parts, "\n\n"), nil
}

func texts(conn *sql.Conn, query string) ([]string, error) {
	rows, err := conn.QueryContext(Ctx(), query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := []string{}
	for rows.Next() {
		text := ""
		if err := rows.Scan(&text); err != nil {
			return nil, err
		}
		found = append(found, text)
	}
	return found, rows.Err()
}

// serverConfig returns the config for the database that every server has.
func serverConfig(server DBConfig) db.Config {
	if IsMySQLFamily(server.Name) {
		return db.Config{Driver: "mysql", Name: "mysql", User: mysqlUser, Pass: mysqlPass, Host: mysqlHost, Port: strconv.Itoa(server.Port)}
	}
	return db.Config{Driver: "pgx", Name: "postgres", User: postgresUser, Pass: postgresPass, Host: postgresHost, Port: strconv.Itoa(server.Port)}
}

func serverOf(config db.Config) db.Config {
	config.Name = map[string]string{"mysql": "mysql", "pgx": "postgres"}[config.Driver]
	return config
}

func createDatabase(server DBConfig, options string) (db.Config, error) {
	config := serverConfig(server)
	config.Name = "fastschema_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if config.Driver == "mysql" {
		options = " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"
	}
	return config, onDatabase(serverOf(config), func(conn *sql.Conn) error {
		_, err := conn.ExecContext(Ctx(), "CREATE DATABASE "+config.Name+options)
		return err
	})
}

// disconnect ends the connections that a test has left. They can hold locks, and PostgreSQL does
// not remove a database that has any. For MySQL, the timeout of the locks is enough.
func disconnect(config db.Config) error {
	if config.Driver != "pgx" {
		return nil
	}
	return onDatabase(serverOf(config), func(conn *sql.Conn) error {
		_, err := conn.ExecContext(Ctx(), "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1", config.Name)
		return err
	})
}

func dropDatabase(config db.Config) error {
	if err := disconnect(config); err != nil {
		return err
	}
	return onDatabase(serverOf(config), func(conn *sql.Conn) error {
		_, err := conn.ExecContext(Ctx(), "DROP DATABASE "+config.Name)
		return err
	})
}

func onDatabase(config db.Config, do func(conn *sql.Conn) error) error {
	config.Logger = logger.CreateMockLogger(true)
	client, err := entdbadapter.Connect(&config, utils.Must(schema.NewBuilderFromSchemas("", nil)))
	if err != nil {
		return err
	}
	defer client.Close()
	conn, err := client.DB().Conn(context.Background())
	if err != nil {
		return err
	}
	defer conn.Close()
	return do(conn)
}
