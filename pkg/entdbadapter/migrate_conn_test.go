package entdbadapter

import (
	"context"
	"testing"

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
	defer releaseMigrationConn(t.Context(), driver.Dialect(), conn)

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
