package backup

import (
	"database/sql"
	"errors"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/fastschema/fastschema/db"
	"github.com/stretchr/testify/require"
)

type mysqlClient struct {
	db.Client
	conn *sql.DB
}

func (c mysqlClient) DB() *sql.DB     { return c.conn }
func (c mysqlClient) Dialect() string { return dialect.MySQL }

// The connection of Prepare can be closed by the server. Without the mode, the ID 0 changes.
func TestWriteSetsTheModeItself(t *testing.T) {
	conn, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer conn.Close()
	stop := errors.New("stop")
	mock.ExpectExec("SET SESSION sql_mode = 'NO_AUTO_VALUE_ON_ZERO,STRICT_ALL_TABLES'").WillReturnError(stop)
	require.ErrorIs(t, (&Restore{Client: mysqlClient{conn: conn}}).Write(t.Context()), stop)
}
