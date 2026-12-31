package backupservice

import (
	"context"
	stdsql "database/sql"
	"errors"
	"strings"
	"time"

	"entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqlgraph"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
)

// slotRunning is in the column slot of the backup that runs. The column is unique, so the
// database refuses a second one.
const slotRunning = "running"

const mysqlDeadlock = 1213

const (
	queryTimeout = 15 * time.Second
	maxErrorSize = 2000 // bytes that are stored
)

var errRunning = errors.New("a backup is running already")

// store has the queries of the backups. Hooks and the audit log are for content, so they do
// not see the statements. All times are from the clock of the database.
type store struct {
	db      *stdsql.DB
	dialect string
}

func (s *BackupService) store() store { return newStore(s.app.DB()) }

func newStore(client db.Client) store {
	return store{db: client.DB(), dialect: client.Dialect()}
}

func (s store) now() string { return entdbadapter.CurrentTimeSQL[s.dialect] }

// limited returns a context that does not end with the request or the run, because the
// answer to a statement that has changed something must not be lost.
func limited(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), queryTimeout)
}

func (s store) exec(ctx context.Context, builder sql.Querier) (changed bool, err error) {
	ctx, cancel := limited(ctx)
	defer cancel()
	query, args := builder.Query()
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()

	return affected > 0, err
}

func (s store) find(ctx context.Context, where *sql.Predicate) ([]*fs.Backup, error) {
	ctx, cancel := limited(ctx)
	defer cancel()
	query, args := sql.Dialect(s.dialect).
		Select("id", "file", "state", "error", "created_by", "started_at", "finished_at", "size", "records",
			"tables", "tables_total", "not_included", "problems").
		From(sql.Table(fs.BackupTable)).Where(where).OrderBy(sql.Desc("started_at"), sql.Desc("id")).Query()
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	backups := []*fs.Backup{}
	for rows.Next() {
		b := &fs.Backup{}
		if err := rows.Scan(&b.ID, &b.File, &b.State, &b.Error, &b.CreatedBy, &b.StartedAt, &b.FinishedAt, &b.Size,
			&b.Records, &b.Tables, &b.TablesTotal, &b.NotIncluded, &b.Problems); err != nil {
			return nil, err
		}
		backups = append(backups, b)
	}

	return backups, rows.Err()
}

func (s store) get(ctx context.Context, id uuid.UUID) (*fs.Backup, error) {
	backups, err := s.find(ctx, sql.EQ("id", id.String()))
	if err != nil || len(backups) == 0 {
		return nil, err
	}

	return backups[0], nil
}

// expired is true for a backup whose instance has stopped.
func (s store) expired() *sql.Predicate {
	return sql.And(sql.EQ("state", fs.BackupRunning), sql.ExprP("lease_until < "+s.now()))
}

func (s store) isRunning(ctx context.Context) (bool, error) {
	backups, err := s.find(ctx, sql.And(sql.EQ("state", fs.BackupRunning), sql.ExprP("lease_until >= "+s.now())))

	return len(backups) > 0, err
}

func (s store) lease() sql.Querier {
	return sql.Raw(s.now() + " + " + leaseMilliseconds)
}

// insert adds a backup that runs. The error is errRunning if there is one.
func (s store) insert(ctx context.Context, id uuid.UUID, file, createdBy string) error {
	_, err := s.exec(ctx, sql.Dialect(s.dialect).Insert(fs.BackupTable).
		Columns("id", "file", "state", "slot", "lease_until", "error", "created_by", "started_at", "finished_at",
			"size", "records", "tables", "tables_total", "not_included", "problems").
		Values(id.String(), file, fs.BackupRunning, slotRunning, s.lease(), "", createdBy, sql.Raw(s.now()), 0, 0, 0, 0, 0, "", ""))
	// MySQL answers with a deadlock to some of the inserts that want the slot together.
	var mysqlError *mysql.MySQLError
	if sqlgraph.IsUniqueConstraintError(err) || errors.As(err, &mysqlError) && mysqlError.Number == mysqlDeadlock {
		return errRunning
	}

	return err
}

// update changes a backup that still runs. It returns false if another instance thinks that
// it has stopped.
func (s store) update(ctx context.Context, id uuid.UUID, set func(update *sql.UpdateBuilder)) (bool, error) {
	update := sql.Dialect(s.dialect).Update(fs.BackupTable).
		Where(sql.And(sql.EQ("id", id.String()), sql.EQ("state", fs.BackupRunning)))
	set(update)

	return s.exec(ctx, update)
}

// end sets the values of a backup that does not run anymore.
func (s store) end(update *sql.UpdateBuilder, id uuid.UUID, state string, reason error) *sql.UpdateBuilder {
	text := ""
	if reason != nil {
		text = strings.ReplaceAll(reason.Error(), "\x00", "")
		text = strings.ToValidUTF8(text[:min(len(text), maxErrorSize)], "")
	}

	return update.Set("state", state).Set("slot", id.String()).Set("lease_until", 0).
		Set("error", text).Set("finished_at", sql.Raw(s.now()))
}

// giveUp marks a backup whose instance has stopped as failed. Only one instance can do it.
func (s store) giveUp(ctx context.Context, id uuid.UUID) (bool, error) {
	update := sql.Dialect(s.dialect).Update(fs.BackupTable).Where(sql.And(sql.EQ("id", id.String()), s.expired()))

	return s.exec(ctx, s.end(update, id, fs.BackupFailed, errors.New("the app was stopped during the backup")))
}

// giveUpExpired marks all backups whose instances have stopped, and returns them.
func (s store) giveUpExpired(ctx context.Context) ([]*fs.Backup, error) {
	expired, err := s.find(ctx, s.expired())
	if err != nil {
		return nil, err
	}
	backups := []*fs.Backup{}
	for _, b := range expired {
		given, err := s.giveUp(ctx, b.ID)
		if err != nil {
			return backups, err
		}
		if given {
			backups = append(backups, b)
		}
	}

	return backups, nil
}

func (s store) delete(ctx context.Context, id uuid.UUID) error {
	_, err := s.exec(ctx, sql.Dialect(s.dialect).Delete(fs.BackupTable).Where(sql.EQ("id", id.String())))

	return err
}
