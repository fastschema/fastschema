package entdbadapter

import (
	"context"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// If the context ends before the commit, nothing of the transaction stays, and the connection
// can be used at once.
func TestContextEndsBeforeTheCommit(t *testing.T) {
	client, err := NewTestClient(t.TempDir(), createSchemaBuilder())
	require.NoError(t, err)
	defer client.Close()
	_, err = client.DB().Exec("CREATE TABLE notes (title)")
	require.NoError(t, err)
	driver, conn, err := client.(*Adapter).migrationDriver(t.Context())
	require.NoError(t, err)
	defer conn.release(t.Context())

	for range 50 {
		ctx, cancel := context.WithCancel(t.Context())
		tx, err := driver.Tx(ctx)
		require.NoError(t, err)
		require.NoError(t, tx.Exec(ctx, "ALTER TABLE notes RENAME TO memos", []any{}, nil))
		cancel()
		require.ErrorIs(t, tx.Commit(), context.Canceled)
		assert.True(t, isAlive(ctx, driver))
		_, err = execInTx(t.Context(), driver, []string{"INSERT INTO notes VALUES ('first')"})
		require.NoError(t, err)
		_, err = driver.Tx(ctx)
		require.ErrorIs(t, err, context.Canceled)
	}
}

// SQLite has the settings of the migration for each connection, and other queries get it later.
func TestSettingsAfterAMigration(t *testing.T) {
	for _, foreignKeys := range []bool{true, false} {
		client, err := NewTestClient(t.TempDir(), createSchemaBuilder())
		require.NoError(t, err)
		defer client.Close()
		client.DB().SetMaxOpenConns(1)
		setting := func(name string) (value bool) {
			require.NoError(t, client.DB().QueryRow("PRAGMA "+name).Scan(&value))
			return value
		}
		if !foreignKeys {
			_, err = client.DB().Exec("PRAGMA foreign_keys = off")
			require.NoError(t, err)
		}

		// The first one fails between the statements, as ent leaves it then.
		ctx, cancel := context.WithCancel(t.Context())
		_, conn, err := client.(*Adapter).migrationDriver(ctx)
		require.NoError(t, err)
		for _, statement := range []string{"PRAGMA foreign_keys = off", "PRAGMA legacy_alter_table = on"} {
			_, err = conn.ExecContext(ctx, statement)
			require.NoError(t, err)
		}
		cancel()
		conn.release(ctx)
		assert.Equal(t, foreignKeys, setting("foreign_keys"))
		assert.False(t, setting("legacy_alter_table"))

		require.NoError(t, client.(*Adapter).WithMigrationTx(t.Context(), true, func(db.Client) error { return nil }))
		assert.Equal(t, foreignKeys, setting("foreign_keys"))
	}
}
