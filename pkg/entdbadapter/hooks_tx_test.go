package entdbadapter

import (
	"context"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type requestContext struct {
	fs.Context // Only the type and the values matter.

	values context.Context
}

func (c *requestContext) Value(key any) any { return c.values.Value(key) }

func TestHookContextHasTransaction(t *testing.T) {
	type key struct{}
	var hookCtx context.Context
	hooks := &db.Hooks{}
	hooks.PostDBCreate = []db.PostDBCreate{func(ctx context.Context, _ *schema.Schema, _ *entity.Entity, _ any) error {
		hookCtx = ctx
		return nil
	}}
	sb := utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...))
	client := utils.Must(NewTestClient(t.TempDir(), sb, func() *db.Hooks { return hooks }))
	tx := utils.Must(client.Tx(context.Background()))
	defer func() { require.NoError(t, tx.Rollback()) }()

	values := context.WithValue(context.Background(), key{}, "value")
	for name, ctx := range map[string]context.Context{
		"context": values,
		"request": &requestContext{values: values},
	} {
		t.Run(name, func(t *testing.T) {
			run := func(ctx context.Context, client db.Client) context.Context {
				require.NoError(t, runPostDBCreateHooks(ctx, client, nil, nil, nil))
				assert.Equal(t, "value", hookCtx.Value(key{}))
				_, isRequest := ctx.(fs.Context)
				_, stillRequest := hookCtx.(fs.Context)
				assert.Equal(t, isRequest, stillRequest, "hooks may need the request")
				return hookCtx
			}

			assert.Same(t, ctx, run(ctx, client), "nothing changes without a transaction")
			assert.Nil(t, db.TxFromContext(ctx))

			inTx := run(ctx, tx)
			assert.Same(t, tx, db.TxFromContext(inTx))
			// A hook may write with another client, which is not in the transaction.
			assert.Nil(t, db.TxFromContext(run(inTx, client)))
		})
	}
}
