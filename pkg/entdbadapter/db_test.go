package entdbadapter

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"entgo.io/ent/dialect"
	dialectSql "entgo.io/ent/dialect/sql"
	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewEntClient(t *testing.T) {
	_, err := NewEntClient(&db.Config{
		Driver: "invalid",
	}, &schema.Builder{})
	assert.Equal(t, `sql: unknown driver "invalid" (forgotten import?)`, err.Error())

	_, err = NewEntClient(&db.Config{
		Driver: "mysql",
	}, nil)
	assert.Equal(t, `schema builder is required`, err.Error())

	sql.Register("mysql2", &mysql.MySQLDriver{})

	_, err = NewEntClient(&db.Config{
		Driver: "mysql2",
	}, &schema.Builder{})
	assert.Equal(t, `unsupported driver: mysql2`, err.Error())

	sb := createSchemaBuilder()
	dbClient, err := NewMockExpectClient(func(d *sql.DB) db.Client {
		driver := utils.Must(NewEntClient(&db.Config{
			Driver: "sqlmock",
		}, sb, dialectSql.OpenDB(dialect.MySQL, d)))
		return driver
	}, nil, func(m sqlmock.Sqlmock) {
		m.ExpectBegin()
		m.ExpectQuery("SELECT 1").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	}, false)
	require.NoError(t, err)
	client := dbClient.(EntAdapter)
	assert.NotNil(t, client)

	tx, err := client.Tx(context.Background())
	require.NoError(t, err)
	assert.NotNil(t, tx)

	assert.NotNil(t, client.SchemaBuilder())

	assert.Equal(t, dialect.MySQL, client.Driver().Dialect())
	assert.Equal(t, false, client.IsTx())
	assert.Equal(t, nil, client.Rollback())
	assert.Equal(t, nil, client.Commit())
	_, err = client.Query(context.Background(), "SELECT 1")
	assert.Equal(t, nil, err)
}

func TestNewClient(t *testing.T) {
	config := &db.Config{
		Driver: "sqlmock",
	}

	sb := createSchemaBuilder()

	client, err := NewClient(config, sb)
	require.NoError(t, err)
	assert.NotNil(t, client)
}

func TestNewTestClient(t *testing.T) {
	schemaBuilder := &schema.Builder{}
	client, err := NewTestClient(utils.Must(os.MkdirTemp("", "migrations")), schemaBuilder)
	assert.NoError(t, err)
	assert.NotNil(t, client)
}

func TestAdapterReloadErrorTableNotFound(t *testing.T) {
	// Create a new schema builder
	newSchemaBuilder := createSchemaBuilder()

	// Create a mock changes
	changes := &db.Changes{
		RenameTables: []*db.RenameItem{
			{
				Type:            "table",
				From:            "old_table",
				To:              "new_table",
				IsJunctionTable: true,
			},
		},
	}

	// Create a mock adapter
	adapter := &Adapter{
		config: &db.Config{
			Driver: "sqlmock",
		},
	}

	// Call the Reload function
	_, err := adapter.Reload(context.Background(), newSchemaBuilder, changes, false)
	assert.Error(t, err)
}

func TestAdapterReloadError(t *testing.T) {
	// Create a new schema builder
	newSchemaBuilder := createSchemaBuilder()

	// Create a mock changes
	changes := &db.Changes{
		RenameTables: []*db.RenameItem{
			{
				Type:            "table",
				From:            "user",
				To:              "user",
				IsJunctionTable: true,
			},
		},
	}

	// Create a mock adapter
	adapter := createMockAdapter(t)
	// Call the Reload function
	_, err := adapter.Reload(context.Background(), newSchemaBuilder, changes, false)
	require.Error(t, err)
}

func TestAdapterReloadSuccess(t *testing.T) {
	sb := createSchemaBuilder()
	dbClient, err := NewTestClient(
		utils.Must(os.MkdirTemp("", "test")),
		sb,
	)
	assert.NoError(t, err)

	// Invalid changes
	_, err = dbClient.Reload(context.Background(), sb, &db.Changes{
		RenameTables: []*db.RenameItem{{From: "notfound", To: "notfound2"}},
	}, false, true)
	require.Error(t, err)

	// Success
	renamed := createRenamedSchemaBuilder(t, "vehicles")
	newClient, err := dbClient.Reload(context.Background(), renamed, &db.Changes{
		RenameTables: []*db.RenameItem{{From: "cars", To: "vehicles"}},
	}, false, true)
	require.NoError(t, err)
	_, err = newClient.Exec(context.Background(), "SELECT id FROM vehicles")
	require.NoError(t, err)

	// The clients share their connections, only the new one closes them.
	require.NoError(t, dbClient.Close())
	require.NoError(t, newClient.DB().Ping())
	require.NoError(t, newClient.Close())
	require.Error(t, newClient.DB().Ping())

	// Error database connection
	_, err = newClient.Reload(context.Background(), renamed, nil, false, true)
	require.Error(t, err)
}
