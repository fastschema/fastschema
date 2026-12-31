package backupservice

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/backup"
	"github.com/google/uuid"
)

// Lease runs a function for a backup that was added, and renews its lease until the end.
func Lease(
	ctx context.Context, client db.Client, id uuid.UUID, run func(ctx context.Context, report func(backup.Progress)) error,
) (last backup.Progress, err error) {
	ctx, timeout := context.WithTimeoutCause(ctx, maxRunTime, errTooLong)
	defer timeout()
	ctx, cancel := context.WithCancelCause(ctx)
	progress := atomic.Pointer[backup.Progress]{}
	progress.Store(&backup.Progress{})

	var renewals sync.WaitGroup
	renewals.Go(func() { keepLease(ctx, cancel, newStore(client), id, &progress) })
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
		if err != nil && ctx.Err() != nil {
			err = context.Cause(ctx)
		}
		cancel(nil)
		renewals.Wait()
		last = *progress.Load()
	}()

	return last, run(ctx, func(p backup.Progress) { progress.Store(&p) })
}

func keepLease(
	ctx context.Context, cancel context.CancelCauseFunc, store store, id uuid.UUID, progress *atomic.Pointer[backup.Progress],
) {
	renewed := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(leaseInterval):
		}

		current := progress.Load()
		asked := time.Now()
		ok, err := store.update(ctx, id, func(update *sql.UpdateBuilder) {
			update.Set("lease_until", store.lease()).Set("records", current.Rows).
				Set("tables", current.Tables).Set("tables_total", current.TablesTotal)
		})
		switch {
		case err == nil && ok:
			renewed = asked
		case err == nil:
			cancel(errLeaseLost)
			return
		case store.dialect != dialect.SQLite && time.Since(renewed) > leaseLimit:
			// On SQLite, a long transaction can be the reason. Other instances cannot give the
			// backup up during that either.
			cancel(errLeaseUnknown)
			return
		}
	}
}
