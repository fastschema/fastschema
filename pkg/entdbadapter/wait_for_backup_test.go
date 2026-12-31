package entdbadapter

import (
	"context"
	"regexp"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/stretchr/testify/require"
)

func setBackupPatience(t *testing.T, patience, interval time.Duration) {
	t.Helper()
	beforePatience, beforeInterval := BackupPatience, backupInterval
	BackupPatience, backupInterval = patience, interval
	t.Cleanup(func() { BackupPatience, backupInterval = beforePatience, beforeInterval })
}

func TestWaitForBackup(t *testing.T) {
	require.Greater(t, BackupPatience, fs.BackupLease, "a backup whose instance has crashed must not prevent a start")
	setBackupPatience(t, time.Minute, time.Millisecond)
	number := func(n int) *sqlmock.Rows { return sqlmock.NewRows([]string{"n"}).AddRow(n) }
	for _, name := range []string{dialect.MySQL, dialect.Postgres} {
		connect := func(t *testing.T) (dialect.Driver, sqlmock.Sqlmock) {
			t.Helper()
			conn, mock, err := sqlmock.New()
			require.NoError(t, err)
			t.Cleanup(func() {
				require.NoError(t, mock.ExpectationsWereMet())
				_ = conn.Close()
			})
			return sql.OpenDB(name, conn), mock
		}
		// MySQL has to leave its snapshot before each look.
		look := func(mock sqlmock.Sqlmock, running int) {
			if name == dialect.MySQL {
				mock.ExpectExec("COMMIT").WillReturnResult(sqlmock.NewResult(0, 0))
			}
			mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM ") + "._backups. WHERE .*lease_until >= ").WillReturnRows(number(running))
		}

		t.Run(name+" without the table", func(t *testing.T) {
			driver, mock := connect(t)
			mock.ExpectQuery("SELECT COUNT").WithArgs("_backups").WillReturnRows(number(0))
			require.NoError(t, waitForBackup(t.Context(), driver, nil))
		})
		t.Run(name+" until the end", func(t *testing.T) {
			driver, mock := connect(t)
			mock.ExpectQuery("SELECT COUNT").WillReturnRows(number(1))
			look(mock, 1)
			look(mock, 1)
			look(mock, 0)
			log := logger.CreateMockLogger(true)
			require.NoError(t, waitForBackup(t.Context(), driver, log))
			require.Len(t, log.All(), 1)
			require.Contains(t, log.Last().String(), "waiting for the end of a backup of the database")
		})
		t.Run(name+" gives up", func(t *testing.T) {
			setBackupPatience(t, -time.Second, time.Millisecond)
			driver, mock := connect(t)
			mock.ExpectQuery("SELECT COUNT").WillReturnRows(number(1))
			look(mock, 1)
			require.ErrorIs(t, waitForBackup(t.Context(), driver, nil), ErrBackupRunning)
		})
		t.Run(name+" with an end of the context", func(t *testing.T) {
			setBackupPatience(t, time.Hour, time.Hour)
			driver, mock := connect(t)
			mock.ExpectQuery("SELECT COUNT").WillReturnRows(number(1))
			look(mock, 1)
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			require.ErrorIs(t, waitForBackup(ctx, driver, nil), context.DeadlineExceeded)
		})
	}
	require.NoError(t, waitForBackup(t.Context(), sql.OpenDB(dialect.SQLite, nil), nil), "SQLite has no queue")
}
