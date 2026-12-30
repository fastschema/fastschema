package backupservice

import (
	"context"
	"errors"
	"testing"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/backup"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testClient(t *testing.T) db.Client {
	t.Helper()
	builder, err := schema.NewBuilderFromSchemas("", nil, append(append([]any{}, fs.SystemSchemaTypes...), fs.Backup{})...)
	require.NoError(t, err)
	client, err := entdbadapter.NewTestClient(t.TempDir(), builder)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func addBackup(t *testing.T, s store) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	require.NoError(t, s.insert(t.Context(), id, NewFileName(id), "admin"))
	return id
}

// The clocks of two instances can differ, so only the one of the database counts.
func TestTimesAreFromTheDatabase(t *testing.T) {
	for dialect, now := range entdbadapter.CurrentTimeSQL {
		s := store{dialect: dialect}
		query, args := s.lease().Query()
		assert.Equal(t, now+" + 90000", query)
		assert.Empty(t, args)
	}

	client := testClient(t)
	s := newStore(client)
	id := addBackup(t, s)
	var left int64
	require.NoError(t, client.DB().QueryRow("SELECT lease_until - "+s.now()+" FROM _backups").Scan(&left))
	assert.InDelta(t, leaseTime.Milliseconds(), left, 5000)
	require.ErrorIs(t, s.insert(t.Context(), uuid.New(), "other", "admin"), errRunning)
	given, err := s.giveUp(t.Context(), id)
	require.NoError(t, err)
	assert.False(t, given, "its lease has not ended")
}

// An instance that was asleep must not go on after another one has given its backup up.
func TestLeaseIsLost(t *testing.T) {
	client := testClient(t)
	s := newStore(client)
	id := addBackup(t, s)
	_, err := Lease(t.Context(), client, id, func(ctx context.Context, report func(backup.Progress)) error {
		report(backup.Progress{Tables: 1, TablesTotal: 2, Rows: 3})
		_, err := client.DB().Exec("UPDATE _backups SET lease_until = 1")
		require.NoError(t, err)
		given, err := s.giveUp(ctx, id)
		require.NoError(t, err)
		assert.True(t, given)
		given, err = s.giveUp(ctx, id)
		require.NoError(t, err)
		assert.False(t, given, "only one instance can do it")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * leaseInterval):
			return nil
		}
	})
	require.ErrorIs(t, err, errLeaseLost)
	b, err := s.get(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, fs.BackupFailed, b.State)
	addBackup(t, s) // The slot is free.
}

func TestLeaseShowsTheProgress(t *testing.T) {
	client := testClient(t)
	s := newStore(client)
	id := addBackup(t, s)
	last, err := Lease(t.Context(), client, id, func(ctx context.Context, report func(backup.Progress)) error {
		report(backup.Progress{Tables: 1, TablesTotal: 2, Rows: 3})
		require.Eventually(t, func() bool {
			b, err := s.get(ctx, id)
			return err == nil && b.Records == 3 && b.TablesTotal == 2
		}, 5*leaseInterval, 50*time.Millisecond)
		return nil
	})
	require.NoError(t, err)
	assert.EqualValues(t, 3, last.Rows)

	_, err = Lease(t.Context(), client, id, func(context.Context, func(backup.Progress)) error { panic("oh") })
	require.EqualError(t, err, "panic: oh")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errShutdown)
	_, err = Lease(ctx, client, id, func(ctx context.Context, _ func(backup.Progress)) error { return errors.New("closed") })
	require.ErrorIs(t, err, errShutdown, "the reason and not what follows from it")
}

// The database has stored the result, but the connection breaks before the answer.
func TestResultWithoutAnswer(t *testing.T) {
	for _, state := range []string{fs.BackupSuccess, fs.BackupFailed} {
		conn, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer conn.Close()
		id := uuid.Must(uuid.NewV7())
		mock.ExpectExec("UPDATE").WillReturnError(errors.New("the connection is lost"))
		mock.ExpectExec("UPDATE").WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows(make([]string, 13)).AddRow(id.String(), "", state, "", "", 0, 0, 0, 0, 0, 0, "", ""))
		s := store{db: conn, dialect: "postgres"}
		stored := s.finish(id, fs.BackupSuccess, func(update *sql.UpdateBuilder) { s.end(update, id, fs.BackupSuccess, nil) }, t.Logf)
		assert.Equal(t, state == fs.BackupSuccess, stored, state)
		require.NoError(t, mock.ExpectationsWereMet())
	}
}

func TestManyProblemsAreShortened(t *testing.T) {
	problems := make([]backup.Problem, maxNames+3)
	for i := range problems {
		problems[i] = backup.Problem{Table: "a", Column: "b", Rows: 2}
	}
	assert.Len(t, shortenProblems(problems[:maxNames]), maxNames)
	short := shortenProblems(problems)
	require.Len(t, short, maxNames+1)
	assert.Equal(t, backup.Problem{Table: "*", Column: "*", Reason: "has such values in 3 more columns", Rows: 6}, short[maxNames])
}
