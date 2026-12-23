package entdbadapter

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/require"
)

// Requests that write at the same time must wait for each other.
func TestSQLiteConcurrentTransactions(t *testing.T) {
	client, err := NewClient(&db.Config{
		Driver: "sqlite", Name: filepath.Join(t.TempDir(), "test.db"), MigrationDir: t.TempDir(),
	}, utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	const writers = 20
	ctx := context.Background()
	errs := make(chan error, writers)
	for range writers {
		go func() {
			errs <- db.WithTx(client, ctx, func(tx db.Client) error {
				roles, err := tx.Model("role")
				if err != nil {
					return err
				}
				if _, err := roles.Query().Count(ctx); err != nil {
					return err
				}
				_, err = roles.Create(ctx, entity.New().Set("name", utils.RandomString(12)))
				return err
			})
		}()
	}
	for range writers {
		require.NoError(t, <-errs)
	}
	require.Equal(t, writers, utils.Must(utils.Must(client.Model("role")).Query().Count(ctx)))
}

// A transaction must not keep others from writing before it is used.
func TestSQLiteUnusedTransaction(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "section.json"), []byte(`{"name": "section", "namespace": "sections",
		"label_field": "name", "fields": [{"type": "string", "name": "name", "label": "Name", "sortable": true},
		{"type": "uint64", "name": "id", "label": "ID", "db": {"key": "PRI", "increment": true}}]}`), 0o600))
	client, err := NewTestClient(t.TempDir(), utils.Must(schema.NewBuilderFromDir(dir)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	insert := "INSERT INTO sections (name) VALUES ('a')"

	for _, end := range []func(db.Client) error{db.Client.Commit, db.Client.Rollback} {
		tx, err := client.Tx(ctx)
		require.NoError(t, err)
		_, err = client.Exec(ctx, insert)
		require.NoError(t, err)
		require.NoError(t, end(tx))
		require.ErrorIs(t, end(tx), sql.ErrTxDone)
		_, err = tx.Exec(ctx, insert)
		require.ErrorIs(t, err, sql.ErrTxDone)
	}

	// The first statement begins it.
	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, insert)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	require.ErrorIs(t, tx.Commit(), sql.ErrTxDone)
	require.Equal(t, 2, utils.Must(utils.Must(client.Model("section")).Query().Count(ctx)))
}
