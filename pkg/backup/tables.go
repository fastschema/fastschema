package backup

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
)

// systemTable says what a backup does with the rows of a system schema.
type systemTable struct {
	// leftOut is why the rows are not in the backup, empty if they are.
	leftOut string
	// reset has the values that some columns get instead of the stored ones.
	reset map[string]any
}

// systemTables needs a line for each system schema, a test checks that. A new one is either
// a part of the content of an app, or its rows must not exist twice.
var systemTables = map[string]systemTable{
	"role":       {},
	"permission": {},
	"user":       {}, // with the hashes of the passwords
	"file":       {}, // only the records
	"_activity":  {}, // the audit log
	"migration":  {}, // the applied ones, so that they are not pending after a restore

	fs.APIKeySchema:     {}, // with the hashes of the keys
	fs.WebhookSchema:    {}, // with the encrypted secrets
	fs.AuthIssuerSchema: {}, // the accounts of a provider belong to it

	fs.ContentVersionSchema: {}, // they refer to records by table and ID, which stay the same
	// When a job has run, but not that an instance runs it now.
	fs.PluginJobSchema: {reset: map[string]any{"lease": "", "lease_until": int64(0)}},

	"session":                {leftOut: "sessions and one-time codes, everybody has to sign in again"},
	fs.WebhookDeliverySchema: {leftOut: "messages of webhooks, a copy would send them again"},
	fs.SchemaVersionSchema:   {leftOut: "former versions of the schemas, the backup has the current one"},
	fs.BackupSchema:          {leftOut: "the list of backups"},
}

// source is a table of the backup with what is needed to read it.
type source struct {
	table    *entdbadapter.StoredTable
	reset    map[string]any
	problems problems
}

type tablesClient interface {
	StoredTables() ([]*entdbadapter.StoredTable, error)
}

func storedTables(client db.Client) ([]*entdbadapter.StoredTable, error) {
	adapter, ok := client.(tablesClient)
	if !ok || client.DB() == nil {
		return nil, fmt.Errorf("a backup needs the client of the app and not %T", client)
	}

	return adapter.StoredTables()
}

// chooseTables divides the tables of the app into those of the backup and the others.
func chooseTables(tables []*entdbadapter.StoredTable) (sources []*source, leftOut []LeftOut) {
	leftOut = []LeftOut{}
	for _, table := range tables {
		rule := systemTables[table.Schema]
		if rule.leftOut != "" {
			leftOut = append(leftOut, LeftOut{Table: table.Name, Reason: rule.leftOut})
			continue
		}
		sources = append(sources, &source{table: table, reset: rule.reset})
	}

	return sources, leftOut
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// columnQueries return the names of all tables and columns, and the engines of MySQL.
var columnQueries = map[string]string{
	dialect.SQLite: `SELECT t.name, c.name, '' FROM sqlite_master t JOIN pragma_table_info(t.name) c
		WHERE t.type = 'table' AND t.name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY t.name, c.cid`,
	dialect.MySQL: `SELECT c.TABLE_NAME, c.COLUMN_NAME, COALESCE(t.ENGINE, '') FROM INFORMATION_SCHEMA.COLUMNS c
		JOIN INFORMATION_SCHEMA.TABLES t ON t.TABLE_SCHEMA = c.TABLE_SCHEMA AND t.TABLE_NAME = c.TABLE_NAME
		WHERE c.TABLE_SCHEMA = DATABASE() AND t.TABLE_TYPE = 'BASE TABLE' ORDER BY c.TABLE_NAME, c.ORDINAL_POSITION`,
	dialect.Postgres: `SELECT t.relname, c.attname, '' FROM pg_catalog.pg_class t
		JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
		JOIN pg_catalog.pg_attribute c ON c.attrelid = t.oid AND c.attnum > 0 AND NOT c.attisdropped
		WHERE n.nspname = CURRENT_SCHEMA() AND t.relkind IN ('r', 'p') ORDER BY t.relname, c.attnum`,
}

type databaseTable struct {
	name    string
	engine  string
	columns []string
}

func (t *databaseTable) has(column string) bool {
	return slices.ContainsFunc(t.columns, func(name string) bool { return strings.EqualFold(name, column) })
}

// databaseTables returns the tables that exist, by their names in lower case, because MySQL
// can store them so.
func databaseTables(ctx context.Context, conn querier, dialectName string) (map[string]*databaseTable, error) {
	rows, err := conn.QueryContext(ctx, columnQueries[dialectName])
	if err != nil {
		return nil, fmt.Errorf("reading the names of the tables: %w", err)
	}
	defer rows.Close()

	tables := map[string]*databaseTable{}
	for rows.Next() {
		var table, column, engine string
		if err := rows.Scan(&table, &column, &engine); err != nil {
			return nil, err
		}
		key := strings.ToLower(table)
		if tables[key] == nil {
			tables[key] = &databaseTable{name: table, engine: engine}
		}
		tables[key].columns = append(tables[key].columns, column)
	}

	return tables, rows.Err()
}

// compareTables returns what no schema knows. It is an error if the database misses a column
// or cannot give a consistent copy of a table.
func compareTables(tables []*entdbadapter.StoredTable, existing map[string]*databaseTable) (NotIncluded, error) {
	unknown := NotIncluded{Tables: []string{}, Columns: []string{}}
	known := map[string]bool{db.ManagedObjectsTable: true} // the migration of a restore writes it
	for _, table := range tables {
		key := strings.ToLower(table.Name)
		known[key] = true
		stored := existing[key]
		if stored == nil {
			return unknown, fmt.Errorf("the table %s does not exist. Apply the pending migrations first", table.Name)
		}
		if stored.engine != "" && !strings.EqualFold(stored.engine, "InnoDB") {
			return unknown, fmt.Errorf("the table %s uses the engine %s, which cannot be read while the app writes. "+
				"Change it to InnoDB", table.Name, stored.engine)
		}
		for _, field := range table.Fields {
			if !stored.has(field.Name) {
				return unknown, fmt.Errorf("the column %s of the table %s does not exist. Apply the pending migrations first", field.Name, table.Name)
			}
		}
		for _, column := range stored.columns {
			if !hasField(table, column) {
				unknown.Columns = append(unknown.Columns, table.Name+"."+column)
			}
		}
	}
	for key, table := range existing {
		if !known[key] {
			unknown.Tables = append(unknown.Tables, table.name)
		}
	}
	slices.Sort(unknown.Tables)

	return unknown, nil
}

func hasField(table *entdbadapter.StoredTable, column string) bool {
	return slices.ContainsFunc(table.Fields, func(field *schema.Field) bool { return strings.EqualFold(field.Name, column) })
}
