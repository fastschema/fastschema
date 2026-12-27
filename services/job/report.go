package jobservice

import (
	"context"
	"fmt"
	"sync"

	"github.com/fastschema/fastschema/fs"
)

const missingTable = "The table for jobs does not exist. Generate the migration for it and apply it, or set DB_MIGRATION_MODE=auto"

// reports remembers what is already in the log, because each scheduled time can have the
// same problem.
type reports struct {
	mu      sync.Mutex
	last    map[*job]string
	missing bool // the table
}

func (s *JobService) warnf(j *job, format string, args ...any) {
	s.app.Logger().Warn(fmt.Sprintf("plugin %s: job %s: %s", j.Plugin(), j.Name(), fmt.Sprintf(format, args...)))
}

func (s *JobService) warnAboutInterruption(j *job, row *fs.PluginJob) {
	if row.State == stateRunning || row.State == stateWaiting {
		s.warnf(j, "the last run has no result, because its instance of the app has stopped")
	}
}

// checkTable warns once if the table does not exist, and returns whether that is so.
func (s *JobService) checkTable(ctx context.Context) (missing bool) {
	client, ok := s.app.DB().(interface {
		HasTable(ctx context.Context, name string) (bool, error)
	})
	if !ok {
		return false
	}

	ctx, cancel := queryContext(ctx)
	defer cancel()
	exists, err := client.HasTable(ctx, fs.PluginJobTable)
	missing = err == nil && !exists

	s.reports.mu.Lock()
	defer s.reports.mu.Unlock()
	if missing && !s.reports.missing {
		s.app.Logger().Warn("The jobs of plugins do not run. " + missingTable)
	}
	s.reports.missing = missing

	return missing
}

// reportError logs an error of the database, unless the last one of the job was the same.
// It returns true if the reason is that the table does not exist.
func (s *JobService) reportError(ctx context.Context, j *job, err error) (missing bool) {
	text := ""
	if err != nil {
		if s.checkTable(ctx) {
			return true
		}
		text = err.Error()
	}

	s.reports.mu.Lock()
	defer s.reports.mu.Unlock()
	if err == nil {
		s.reports.missing = false
	}
	if text != "" && text != s.reports.last[j] {
		s.app.Logger().Errorf("plugin %s: job %s: the state cannot be read or changed: %v", j.Plugin(), j.Name(), err)
	}
	if s.reports.last == nil {
		s.reports.last = map[*job]string{}
	}
	s.reports.last[j] = text

	return false
}
