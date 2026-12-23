package authservice

import (
	"context"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/utils"
)

const (
	sessionCleanupInterval = time.Hour
	// The rows are loaded for the hooks, so not all of them are deleted at once.
	sessionCleanupBatch = 1000
)

// StartSessionCleanup removes expired sessions now and then every hour until the
// returned function is called.
func (as *AuthService) StartSessionCleanup(log logger.Logger) (stop func()) {
	return utils.RunPeriodically(sessionCleanupInterval, func(ctx context.Context) error {
		_, err := as.CleanupExpiredSessions(ctx)
		if err != nil && ctx.Err() == nil {
			log.Errorf("failed to remove expired sessions: %v", err)
		}
		return err
	})
}

// CleanupExpiredSessions removes expired sessions from the database
func (as *AuthService) CleanupExpiredSessions(ctx context.Context) (removed int, err error) {
	now := time.Now()
	for {
		sessions, err := db.Builder[*fs.Session](as.DB()).
			Where(db.LT("expires_at", now)).
			Select("id").
			Limit(sessionCleanupBatch).
			Get(ctx)
		if err != nil || len(sessions) == 0 {
			return removed, err
		}

		affected, err := db.Builder[*fs.Session](as.DB()).
			Where(db.In("id", utils.Map(sessions, func(session *fs.Session) any { return session.ID }))).
			Delete(ctx)
		removed += affected
		if err != nil || len(sessions) < sessionCleanupBatch {
			return removed, err
		}
	}
}
