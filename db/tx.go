package db

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/fastschema/fastschema/pkg/errors"
)

var savepointID atomic.Uint64

// WithTx runs fn in a transaction. The transaction is committed if fn returns
// nil and rolled back if fn returns an error or panics; a panic is not recovered.
//
// If client is already a transaction, fn runs in a savepoint of it: a failure
// undoes only the work of fn, and only the owner of the transaction ends it.
func WithTx(client Client, c context.Context, fn func(tx Client) error) (err error) {
	if client.IsTx() {
		return withSavepoint(client, c, fn)
	}

	var tx Client

	if tx, err = client.Tx(c); err != nil {
		return errors.BadRequest("error while starting transaction")
	}

	returned := false
	defer func() {
		if !returned {
			// fn panicked: undo its work and let the panic continue.
			_ = tx.Rollback()
			return
		}

		if err != nil {
			if e := tx.Rollback(); e != nil {
				err = fmt.Errorf("error while rolling back transaction: %w, original error: %w", e, err)
			}
		} else {
			if e := tx.Commit(); e != nil {
				err = fmt.Errorf("error while committing transaction: %w", e)
			}
		}
	}()

	err = fn(tx)
	returned = true

	return err
}

func withSavepoint(tx Client, c context.Context, fn func(tx Client) error) (err error) {
	// Names must be unique: MySQL replaces a savepoint that has the same name.
	name := fmt.Sprintf("fs_savepoint_%d", savepointID.Add(1))
	if _, err = tx.Exec(c, "SAVEPOINT "+name); err != nil {
		return fmt.Errorf("error while creating savepoint: %w", err)
	}

	// The savepoint has to be closed even if fn ended because c was canceled.
	c = context.WithoutCancel(c)

	var hooks *CommitHooks
	hookCount := 0
	if notifier, ok := tx.(commitNotifier); ok {
		hooks = notifier.CommitHooks()
		hookCount = hooks.len()
	}

	rollback := func() error {
		if hooks != nil {
			hooks.truncate(hookCount)
		}

		_, e := tx.Exec(c, "ROLLBACK TO SAVEPOINT "+name)
		if e != nil {
			// The work of fn cannot be undone separately. End the whole
			// transaction so that it cannot be committed by the outer caller.
			_ = tx.Rollback()
		}
		return e
	}

	returned := false
	defer func() {
		if !returned {
			_ = rollback()
			return
		}

		if err != nil {
			if e := rollback(); e != nil {
				err = fmt.Errorf("error while rolling back savepoint: %w, original error: %w", e, err)
			}
			return
		}

		if _, e := tx.Exec(c, "RELEASE SAVEPOINT "+name); e != nil {
			_ = rollback()
			err = fmt.Errorf("error while releasing savepoint: %w", e)
		}
	}()

	err = fn(tx)
	returned = true

	return err
}
