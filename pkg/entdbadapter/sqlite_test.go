package entdbadapter

import (
	"context"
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
