// Package backupservice makes backups of the database on the server, which root users can
// download. The table of the backups makes sure that all instances of an app together make
// one at a time.
package backupservice

import (
	"context"
	stdsql "database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
)

type AppLike interface {
	DB() db.Client
	Logger() logger.Logger
}

// Options are the settings of the backups.
type Options struct {
	Dir        string
	Keep       int
	AppVersion string
	// Schemas returns the content of the current schema files, and a check that they belong
	// to what the transaction of the backup sees.
	Schemas func() (map[string]json.RawMessage, func(ctx context.Context, tx *stdsql.Tx) error, error)
	// Record writes to the audit log. It can be nil.
	Record func(ctx context.Context, action, id string)
}

const (
	// leaseTime is how long a backup counts as running after the last sign of life of its
	// instance.
	leaseTime     = 90 * time.Second
	leaseInterval = 2 * time.Second // The dashboard shows the progress from it.
	// leaseLimit is when an instance that cannot renew its lease has to stop, before others
	// think that it has.
	leaseLimit = 60 * time.Second

	// maxRunTime is the limit for a backup that hangs. No schema can be changed during one.
	maxRunTime = 12 * time.Hour

	// stopLimit is for a canceled backup to remove its file.
	stopLimit = 5 * time.Second
)

var errShutdown = errors.New("the app was shut down during the backup")

type BackupService struct {
	app     AppLike
	options *Options // nil if backups are off

	mu       sync.Mutex // protects stopping, and that no run begins after Stop
	stopping bool
	runs     sync.WaitGroup
	runCtx   context.Context
	abort    context.CancelCauseFunc
}

func New(app AppLike) *BackupService {
	s := &BackupService{app: app}
	s.runCtx, s.abort = context.WithCancelCause(context.Background())

	return s
}

// Configure turns the backups on. It must be called before CreateResource.
func (s *BackupService) Configure(options Options) {
	if options.Keep <= 0 {
		options.Keep = fs.DefaultBackupKeep
	}
	s.options = &options
}

// IsEnabled reports whether the server makes backups.
func (s *BackupService) IsEnabled() bool { return s.options != nil }

// Start removes in the background what an instance that has stopped during a backup has left.
func (s *BackupService) Start() {
	if !s.IsEnabled() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return
	}
	s.runs.Go(func() {
		// With manual migrations, the table can be missing.
		if err := s.sweep(s.runCtx); err != nil && s.runCtx.Err() == nil {
			s.app.Logger().Warn("backups: cannot look for backups that were interrupted: " + err.Error())
		}
	})
}

// Stop cancels a backup that runs. It returns when its file is removed, or after some
// seconds.
func (s *BackupService) Stop() {
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	s.abort(errShutdown)

	finished := make(chan struct{})
	go func() {
		s.runs.Wait()
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(stopLimit):
	}
}

// Running reports whether an instance makes a backup now. If the database does not answer,
// it is up to the next statement of the caller to say so.
func (s *BackupService) Running(ctx context.Context) bool {
	if !s.IsEnabled() {
		return false
	}
	running, err := s.store().isRunning(ctx)

	return err == nil && running
}
