package activityservice

import (
	"context"
	"fmt"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
)

// cleanupInterval is how often expired audit rows are purged. Daily is enough:
// each run only deletes the day's worth of newly-expired rows.
const cleanupInterval = 24 * time.Hour

// StartRetentionCleanup launches a background loop that periodically deletes
// audit rows older than retentionDays. A non-positive retentionDays keeps rows
// forever (no cleanup). Safe to call once; call StopRetentionCleanup to stop.
func (s *ActivityService) StartRetentionCleanup(retentionDays int) {
	if retentionDays <= 0 {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.cleanupCancel = cancel

	go s.runRetentionLoop(ctx, retentionDays)
}

// StopRetentionCleanup stops the background cleanup loop (no-op if not running).
func (s *ActivityService) StopRetentionCleanup() {
	if s.cleanupCancel != nil {
		s.cleanupCancel()
		s.cleanupCancel = nil
	}
}

func (s *ActivityService) runRetentionLoop(ctx context.Context, retentionDays int) {
	// Purge once on start so a restart reclaims a backlog, then on each tick.
	s.PurgeExpired(ctx, retentionDays)

	ticker := time.NewTicker(cleanupInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.PurgeExpired(ctx, retentionDays)
		}
	}
}

// purgeBatchSize limits how many rows are deleted at once, because the rows are
// loaded for the hooks. The first run can find a very large number of them.
const purgeBatchSize = 1000

// PurgeExpired deletes audit rows created before the retention cutoff. Errors
// are logged and swallowed; cleanup is best-effort and must never crash the app.
func (s *ActivityService) PurgeExpired(ctx context.Context, retentionDays int) {
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays)

	affected, err := s.purge(ctx, cutoff)
	if err != nil {
		s.Logger().Warn(fmt.Sprintf("audit: retention cleanup failed: %v", err))
	}

	if affected > 0 {
		s.Logger().Info(fmt.Sprintf("audit: retention cleanup removed %d expired rows", affected))
	}
}

func (s *ActivityService) purge(ctx context.Context, cutoff time.Time) (total int, err error) {
	for {
		rows, err := db.Builder[*fs.Activity](s.DB()).
			Where(db.LT("created_at", cutoff)).
			Select("id").
			Limit(purgeBatchSize).
			Get(ctx)
		if err != nil {
			return total, err
		}

		if len(rows) > 0 {
			affected, err := db.Builder[*fs.Activity](s.DB()).
				Where(db.In("id", utils.Map(rows, func(row *fs.Activity) any { return row.ID }))).
				Delete(ctx)
			if err != nil {
				return total, err
			}
			total += affected
		}

		if len(rows) < purgeBatchSize {
			break
		}
	}

	// A soft delete keeps the rows, but the retention is meant to remove them.
	if s.DB().Config().UseSoftDeletes {
		placeholder := "?"
		if s.DB().Config().Driver == "pgx" {
			placeholder = "$1"
		}

		_, err = s.DB().Exec(
			ctx,
			"DELETE FROM _activities WHERE deleted_at IS NOT NULL AND created_at < "+placeholder,
			cutoff,
		)
	}

	return total, err
}
