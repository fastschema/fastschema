package backupservice

import (
	"context"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/backup"
	"github.com/google/uuid"
)

// RunCommand runs a backup that is not made by the server. If the database has the table of
// the backups, the servers know that until the end, so that they change no schema.
func RunCommand(ctx context.Context, client db.Client, run func(ctx context.Context, report func(backup.Progress)) error) error {
	tables, ok := client.(interface {
		HasTable(ctx context.Context, name string) (bool, error)
	})
	if !ok {
		return run(ctx, nil)
	}
	if exists, err := tables.HasTable(ctx, fs.BackupTable); err != nil {
		return err
	} else if !exists {
		return run(ctx, nil)
	}

	store := newStore(client)
	expired, err := store.find(ctx, store.expired())
	if err != nil {
		return err
	}
	for _, b := range expired {
		if _, err := store.giveUp(ctx, b.ID); err != nil {
			return err
		}
	}
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	if err := store.insert(ctx, id, NewFileName(id), "command line"); err != nil {
		return err
	}
	_, err = Lease(ctx, client, id, run)
	if e := store.delete(ctx, id); err == nil {
		err = e
	}

	return err
}
