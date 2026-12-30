package backupservice

import (
	"context"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/backup"
)

// sweep marks the backups of instances that have stopped as failed and removes their files.
func (s *BackupService) sweep(ctx context.Context) error {
	store := s.store()
	expired, err := store.find(ctx, store.expired())
	if err != nil {
		return err
	}
	for _, b := range expired {
		given, err := store.giveUp(ctx, b.ID)
		if err != nil {
			return err
		}
		if !given {
			continue
		}
		s.app.Logger().Warn("backups: " + b.File + " was interrupted")
		s.removeFile(b)
	}

	return nil
}

// removeFile returns false if the file is still there.
func (s *BackupService) removeFile(b *fs.Backup) bool {
	path, err := s.path(b)
	if err != nil {
		s.app.Logger().Errorf("backups: no file is removed: %v", err)
		return true
	}
	if err := backup.RemoveFile(path); err != nil {
		s.app.Logger().Errorf("backups: cannot remove a file: %v", err)
		return false
	}

	return true
}

// prune removes all but the newest backups with the state.
func (s *BackupService) prune(ctx context.Context, state string) error {
	backups, err := s.store().find(ctx, sql.EQ("state", state))
	if err != nil {
		return err
	}
	for _, b := range backups[min(len(backups), s.options.Keep):] {
		if !s.removeFile(b) {
			continue // The next backup tries it again.
		}
		if err := s.store().delete(ctx, b.ID); err != nil {
			return err
		}
	}

	return nil
}
