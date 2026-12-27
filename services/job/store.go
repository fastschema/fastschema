package jobservice

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/google/uuid"
)

// The states of a run.
const (
	stateWaiting = "waiting" // for a place
	stateRunning = "running"
	stateSuccess = "success"
	stateFailed  = "failed"
	// stateInterrupted is not stored: the instance has stopped during the run.
	stateInterrupted = "interrupted"
)

const (
	// leaseTime is how long an instance has a job after its last sign of life. It is much
	// longer than the time between these signs, because the clocks of the instances differ.
	leaseTime     = 90 * time.Second
	leaseInterval = 20 * time.Second
	// leaseLimit is when an instance that cannot renew its lease has to end the run,
	// before another one can begin.
	leaseLimit = 50 * time.Second
	leaseRetry = 2 * time.Second

	// maxClockDifference is more than the clocks of instances should ever differ. A later
	// time in the database is from a clock that was wrong.
	maxClockDifference = 10 * time.Minute

	queryTimeout = 10 * time.Second
	maxErrorSize = 1024 // bytes that are stored
)

// jobID is the same on all instances, so that they cannot create two rows for a job. A
// unique index would ignore the case of the names on MySQL.
func jobID(plugin, name string) uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("fastschema:plugin-job:"+plugin+"/"+name))
}

// store has the queries of the jobs. Each change is one statement, whose condition
// decides which instance makes it. Hooks and the audit log are for content. They must not
// see the statements, because an error of a hook would stop all jobs.
type store struct {
	client db.Client
	end    context.Context // of all statements, at the end of a shutdown
}

func (s *JobService) store() store {
	client := s.app.DB()
	if hooked, ok := client.(interface{ WithoutHooks() db.Client }); ok {
		client = hooked.WithoutHooks()
	}

	return store{client: client, end: s.queryCtx}
}

// context is not canceled when a shutdown begins, because the answer to a statement that
// has changed something must not be lost.
func (s store) context(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), queryTimeout)
	stop := context.AfterFunc(s.end, cancel)

	return ctx, func() {
		stop()
		cancel()
	}
}

func (s store) exec(ctx context.Context, builder sql.Querier) (changed bool, err error) {
	ctx, cancel := s.context(ctx)
	defer cancel()
	query, args := builder.Query()
	result, err := s.client.Exec(ctx, query, args...)
	if err != nil {
		return false, err
	}

	affected, err := result.RowsAffected()
	return affected > 0, err
}

func (s store) update(id uuid.UUID) *sql.UpdateBuilder {
	return sql.Dialect(s.client.Dialect()).Update(fs.PluginJobTable).Where(sql.EQ("id", id))
}

// rows returns the stored rows of the jobs by their ID.
func (s store) rows(ctx context.Context, ids ...any) (map[uuid.UUID]*fs.PluginJob, error) {
	ctx, cancel := s.context(ctx)
	defer cancel()
	build := sql.Dialect(s.client.Dialect())
	query, args := build.Select("plugin", "name", "due_at", "scheduled_at", "started_at", "finished_at", "duration_ms",
		"state", "error", "last_success_at", "lease", "lease_until").
		From(build.Table(fs.PluginJobTable)).Where(sql.In("id", ids...)).Query()
	rows, err := db.Query[*fs.PluginJob](ctx, s.client, query, args...)
	if err != nil {
		return nil, err
	}

	result := make(map[uuid.UUID]*fs.PluginJob, len(rows))
	for _, row := range rows {
		// The databases return an ID in different types.
		row.ID = jobID(row.Plugin, row.Name)
		result[row.ID] = row
	}

	return result, nil
}

// row returns the row of a job and creates it if necessary.
func (s store) row(ctx context.Context, j *job) (*fs.PluginJob, error) {
	rows, err := s.rows(ctx, j.id)
	if err != nil {
		return nil, err
	}
	if row := rows[j.id]; row != nil {
		return row, nil
	}

	// Another instance can create it at the same time.
	if _, err = s.exec(ctx, sql.Dialect(s.client.Dialect()).Insert(fs.PluginJobTable).
		Columns("id", "plugin", "name", "due_at", "scheduled_at", "started_at", "finished_at", "duration_ms",
			"state", "error", "last_success_at", "lease", "lease_until").
		Values(j.id, j.Plugin(), j.Name(), 0, 0, 0, 0, 0, "", "", 0, "", 0).
		OnConflict(sql.ConflictColumns("id"), sql.ResolveWithIgnore())); err != nil {
		return nil, err
	}

	return &fs.PluginJob{ID: j.id, Plugin: j.Plugin(), Name: j.Name()}, nil
}

// isDecided reports whether the scheduled time was run or skipped.
func isDecided(row *fs.PluginJob, at, now time.Time) bool {
	return row.DueAt >= at.UnixMilli() && row.DueAt <= now.Add(maxClockDifference).UnixMilli()
}

// undecided is the condition for !isDecided.
func undecided(at, now time.Time) *sql.Predicate {
	return sql.Or(sql.LT("due_at", at.UnixMilli()), sql.GT("due_at", now.Add(maxClockDifference).UnixMilli()))
}

func isLeased(row *fs.PluginJob, now time.Time) bool { return row.LeaseUntil >= now.UnixMilli() }

// skip decides that a scheduled time does not run, because the job still runs.
func (s store) skip(ctx context.Context, j *job, at, now time.Time) (bool, error) {
	return s.exec(ctx, s.update(j.id).
		Set("due_at", at.UnixMilli()).
		Where(sql.And(undecided(at, now), sql.GTE("lease_until", now.UnixMilli()))))
}

// claim takes the job, unless it runs or the scheduled time is decided. For a run that
// somebody starts by hand, the time is the current one and decides nothing. The last run
// must still be the one of the row, because the new run knows its result from there.
func (s store) claim(ctx context.Context, r *run, row *fs.PluginJob, state string, now time.Time) (bool, error) {
	update := s.update(r.job.id).
		Set("scheduled_at", r.scheduledAt.UnixMilli()).
		Set("started_at", now.UnixMilli()).
		Set("finished_at", 0).
		Set("duration_ms", 0).
		Set("state", state).
		Set("error", "").
		Set("lease", r.lease).
		Set("lease_until", now.Add(leaseTime).UnixMilli()).
		Where(sql.And(
			sql.LT("lease_until", now.UnixMilli()),
			sql.EQ("started_at", row.StartedAt), sql.EQ("finished_at", row.FinishedAt),
		))
	if !r.manual {
		update.Set("due_at", r.scheduledAt.UnixMilli()).Where(undecided(r.scheduledAt, now))
	}

	return s.exec(ctx, update)
}

// leased changes the row of a run, unless another instance has the job now.
func (s store) leased(ctx context.Context, r *run, set func(*sql.UpdateBuilder)) (bool, error) {
	update := s.update(r.job.id).Where(sql.EQ("lease", r.lease))
	set(update)

	return s.exec(ctx, update)
}

// renew returns false if another instance has the job now.
func (s store) renew(ctx context.Context, r *run, now time.Time) (bool, error) {
	renewed, err := s.leased(ctx, r, func(update *sql.UpdateBuilder) {
		update.Set("lease_until", now.Add(leaseTime).UnixMilli())
	})
	if renewed || err != nil {
		return renewed, err
	}

	// MySQL does not count a row that already has the value, for example after a change
	// of the clock.
	row, err := s.row(ctx, r.job)
	return err == nil && row.Lease == r.lease, err
}

// hasOneWriter reports whether no instance can claim a job while another transaction
// writes.
func (s store) hasOneWriter() bool { return s.client.Dialect() == dialect.SQLite }

// storedError returns what the databases can store of an error.
func storedError(err error) string {
	if err == nil {
		return ""
	}

	text := strings.ToValidUTF8(strings.ReplaceAll(err.Error(), "\x00", ""), "\uFFFD")
	if len(text) <= maxErrorSize {
		return text
	}

	end := maxErrorSize
	for !utf8.RuneStart(text[end]) {
		end--
	}

	return text[:end]
}
