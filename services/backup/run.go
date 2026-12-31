package backupservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/backup"
	"github.com/google/uuid"
)

var leaseMilliseconds = strconv.FormatInt(leaseTime.Milliseconds(), 10)

var (
	errLeaseLost    = errors.New("canceled, because another instance of the app has given it up")
	errLeaseUnknown = errors.New("canceled, because the database could not be reached for too long")
	errTooLong      = fmt.Errorf("canceled, because it took more than %d hours", maxRunTime/time.Hour)
)

// fileName is what a name in the table must look like. Whoever can write to the table must
// not get other files of the server.
var fileName = regexp.MustCompile(`^backup-\d{8}-\d{6}-[0-9a-f]{12}\.tar\.gz\.age$`)

func (s *BackupService) path(b *fs.Backup) (string, error) {
	if !fileName.MatchString(b.File) {
		return "", fmt.Errorf("the backup %s has the invalid file name %q", b.ID, b.File)
	}

	return filepath.Join(s.options.Dir, b.File), nil
}

// NewFileName returns the name for a backup that begins now. It has no name of the app,
// because it can be in logs and lists of others.
func NewFileName(id uuid.UUID) string {
	return "backup-" + time.Now().UTC().Format("20060102-150405") + "-" + fmt.Sprintf("%x", id[10:]) + backup.Extension
}

// CheckServer returns why a running app cannot make a backup, or nil.
func CheckServer(ctx context.Context, client db.Client) error {
	if client.DB().Stats().MaxOpenConnections == 1 {
		return errors.New("the app has only one connection to the database, which a backup would use until its end. " +
			"Set DB_MAX_OPEN_CONNS to at least 2")
	}
	blocks, err := backup.BlocksWriters(ctx, client)
	if err == nil && blocks {
		err = errors.New("with this journal mode of SQLite, nobody could write during a backup. Use DB_SQLITE_JOURNAL_MODE=wal, " +
			`or stop the app and run "fastschema backup create"`)
	}

	return err
}

// schemasError says why the current schemas cannot be in a backup. The user can change that.
type schemasError struct{ error }

// begin starts a backup and does not wait for its end.
func (s *BackupService) begin(ctx context.Context, createdBy, passphrase string) (*fs.Backup, error) {
	if err := s.sweep(ctx); err != nil {
		return nil, err
	}
	schemas, client, check, err := s.options.Schemas()
	if err != nil {
		return nil, &schemasError{err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return nil, errShutdown
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	file := NewFileName(id)
	if err := s.store().insert(ctx, id, file, createdBy); err != nil {
		return nil, err
	}
	s.runs.Go(func() {
		s.run(client, id, file, backup.Options{
			Passphrase: passphrase, AppVersion: s.options.AppVersion, Schemas: schemas, Check: check,
		})
	})

	return s.store().get(ctx, id)
}

func (s *BackupService) run(client db.Client, id uuid.UUID, file string, options backup.Options) {
	path := filepath.Join(s.options.Dir, file)
	var size int64
	var info *backup.Info
	var manifest *backup.Manifest
	progress, err := Lease(s.runCtx, client, id, func(ctx context.Context, report func(backup.Progress)) (err error) {
		options.Progress = report
		info, manifest, size, err = backup.CreateFile(ctx, path, client, options)
		return err
	})

	if err == nil {
		err = s.succeed(id, progress, size, info, manifest)
	}
	if err == nil {
		s.app.Logger().Infof("backups: %s is complete", file)
		if err := s.prune(context.Background(), fs.BackupSuccess); err != nil {
			s.app.Logger().Errorf("backups: cannot remove an old backup: %v", err)
		}
		return
	}

	s.app.Logger().Errorf("backups: %s has failed: %v", file, err)
	if e := backup.RemoveFile(path); e != nil {
		s.app.Logger().Errorf("backups: cannot remove the file of a failed backup: %v", e)
	}
	s.store().finish(id, fs.BackupFailed, func(update *sql.UpdateBuilder) { s.store().end(update, id, fs.BackupFailed, err) }, s.app.Logger().Errorf)
	if err := s.prune(context.Background(), fs.BackupFailed); err != nil {
		s.app.Logger().Errorf("backups: cannot remove an old entry: %v", err)
	}
}

func (s *BackupService) succeed(id uuid.UUID, progress backup.Progress, size int64, info *backup.Info, manifest *backup.Manifest) error {
	notIncluded, err := json.Marshal(shorten(info.NotIncluded))
	if err != nil {
		return err
	}
	problems, err := json.Marshal(shortenProblems(manifest.Problems))
	if err != nil {
		return err
	}
	if !s.store().finish(id, fs.BackupSuccess, func(update *sql.UpdateBuilder) {
		s.store().end(update, id, fs.BackupSuccess, nil).Set("size", size).Set("records", progress.Rows).
			Set("tables", progress.Tables).Set("tables_total", progress.TablesTotal).Set("not_included", string(notIncluded)).
			Set("problems", string(problems))
	}, s.app.Logger().Errorf) {
		return errors.New("its result could not be stored")
	}

	return nil
}

// maxNames is for a database that the app shares with many other tables.
const maxNames = 100

func shorten(n backup.NotIncluded) backup.NotIncluded {
	for _, names := range []*[]string{&n.Tables, &n.Columns} {
		if more := len(*names) - maxNames; more > 0 {
			*names = append((*names)[:maxNames:maxNames], fmt.Sprintf("and %d more", more))
		}
	}

	return n
}

// finish tries it several times: a backup without a result would prevent the next one until
// its lease has ended.
func (s store) finish(id uuid.UUID, state string, set func(update *sql.UpdateBuilder), logError func(format string, args ...any)) bool {
	for try := range 3 {
		time.Sleep(time.Duration(try) * time.Second)
		changed, err := s.update(context.Background(), id, set)
		if err == nil && !changed {
			// The answer to the try before can be lost.
			var b *fs.Backup
			b, err = s.get(context.Background(), id)
			changed = b != nil && b.State == state
		}
		if err == nil {
			return changed
		}
		logError("backups: the result cannot be stored: %v", err)
	}

	return false
}

func shortenProblems(problems []backup.Problem) []backup.Problem {
	if len(problems) <= maxNames {
		return problems
	}
	more := backup.Problem{Table: "*", Column: "*", Reason: fmt.Sprintf("has such values in %d more columns", len(problems)-maxNames)}
	for _, problem := range problems[maxNames:] {
		more.Rows += problem.Rows
	}

	return append(problems[:maxNames:maxNames], more)
}
