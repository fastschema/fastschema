package entdbadapter

import (
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/go-sql-driver/mysql"
	"github.com/ncruces/go-sqlite3/driver"
)

// mysqlTLS maps the SSL modes of PostgreSQL to the tls parameter of the MySQL
// driver. The driver cannot check the certificate without the host name.
var mysqlTLS = map[string]string{
	"disable": "",
	"allow":   "preferred",
	"prefer":  "preferred",
	"require": "skip-verify",

	"verify-full": "true",
}

// sslMode returns the configured SSL mode. Connections are not encrypted by default.
func sslMode(config *db.Config) string {
	if config.SSLMode == "" {
		return "disable"
	}

	return config.SSLMode
}

// CreateDBDSN create a DSN string for the database connection
func CreateDBDSN(config *db.Config) string {
	switch config.Driver {
	case "mysql":
		dsn := fmt.Sprintf(
			"%s:%s@tcp(%s)/%s?charset=utf8mb4&collation=utf8mb4_unicode_ci&parseTime=true&multiStatements=true",
			config.User,
			config.Pass,
			net.JoinHostPort(config.Host, config.Port),
			url.PathEscape(config.Name),
		)
		if tls := mysqlTLS[sslMode(config)]; tls != "" {
			dsn += "&tls=" + tls
		}

		return dsn

	case "pgx":
		settings := []string{}
		for _, setting := range [][2]string{
			{"host", config.Host},
			{"port", config.Port},
			{"user", config.User},
			{"dbname", config.Name},
			{"password", config.Pass},
			{"sslmode", sslMode(config)},
		} {
			settings = append(settings, setting[0]+"="+quotePostgresSetting(setting[1]))
		}

		return strings.Join(settings, " ")

	case "sqlite":
		options := sqliteOptions
		if config.SQLiteCacheSize > 0 {
			// A negative number is a size in KiB instead of a number of pages.
			options += fmt.Sprintf("&_pragma=cache_size(-%d)", config.SQLiteCacheSize*1024)
		}

		if name, ok := strings.CutPrefix(config.Name, ":memory:"); ok {
			return fmt.Sprintf("file:/fastschema_%s.db?vfs=memdb&_fk=1&%s", sqlitePath.Replace(name), options)
		}

		return fmt.Sprintf(
			"file:%s?_fk=1&%s&_pragma=journal_mode(%s)",
			sqlitePath.Replace(config.Name), options, sqliteJournalMode(config),
		)
	}

	return ""
}

func sqliteJournalMode(config *db.Config) string {
	return strings.ToLower(utils.If(config.SQLiteJournalMode == "", "wal", config.SQLiteJournalMode))
}

func openSQLite(config *db.Config) (*sql.DB, error) {
	if !slices.Contains([]string{"wal", "delete", "truncate", "persist"}, sqliteJournalMode(config)) {
		return nil, fmt.Errorf("the SQLite journal mode %q is not supported", config.SQLiteJournalMode)
	}
	if config.SQLiteCacheSize < 0 {
		return nil, fmt.Errorf("the SQLite cache size %d is negative", config.SQLiteCacheSize)
	}

	if config.SQLiteOnlyMainFile {
		return driver.Open(CreateDBDSN(config), onlyMainFile)
	}

	return sql.Open("sqlite3", CreateDBDSN(config))
}

// sqliteOptions makes queries wait while another connection writes, instead of failing
// with "database is locked". SQLite does not wait if a transaction that has read
// something starts to write, so transactions are locked for writing from the start.
const sqliteOptions = "_txlock=immediate&_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)"

// sqlitePath escapes the characters that end the path of a URI.
var sqlitePath = strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23")

func quotePostgresSetting(value string) string {
	if value != "" && !strings.ContainsAny(value, " \t\r\n\v\f'\\") {
		return value
	}

	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value) + "'"
}

// openMySQL sets the credentials directly, because a DSN has no escapes for them.
func openMySQL(config *db.Config) (*sql.DB, error) {
	if _, ok := mysqlTLS[sslMode(config)]; !ok {
		return nil, fmt.Errorf("the SSL mode %q is not supported for MySQL", config.SSLMode)
	}

	withoutCredentials := config.Clone()
	withoutCredentials.User, withoutCredentials.Pass = "", ""
	mysqlConfig, err := mysql.ParseDSN(CreateDBDSN(withoutCredentials))
	if err != nil {
		return nil, err
	}
	mysqlConfig.User, mysqlConfig.Passwd = config.User, config.Pass
	// Times are read and written in UTC, so NOW() has to return it too.
	mysqlConfig.Params = map[string]string{"time_zone": "'+00:00'"}

	connector, err := mysql.NewConnector(mysqlConfig)
	if err != nil {
		return nil, err
	}

	return sql.OpenDB(connector), nil
}
