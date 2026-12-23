package entdbadapter

import (
	"context"
	"errors"
	"testing"

	"entgo.io/ent/dialect"
	dialectSql "entgo.io/ent/dialect/sql"
	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The connection can be lost after some rows. That must not look like a shorter result.
func TestRowsError(t *testing.T) {
	ctx := context.Background()
	mockDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	client, err := NewEntClient(
		&db.Config{Driver: "sqlmock", MigrationDir: t.TempDir()},
		createSchemaBuilder(),
		dialectSql.OpenDB(dialect.MySQL, mockDB),
	)
	require.NoError(t, err)
	lost := errors.New("connection lost")

	mock.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1).AddRow(2).RowError(1, lost))
	_, err = client.Query(ctx, "SELECT id FROM users")
	assert.ErrorIs(t, err, lost)

	mock.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1).RowError(0, lost))
	_, _, err = queryEntities(ctx, client.(EntAdapter).Driver(), &schema.Schema{}, nil, "SELECT id FROM users", nil)
	assert.ErrorIs(t, err, lost)
}
