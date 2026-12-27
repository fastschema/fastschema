package entdbadapter

import (
	"context"
	"database/sql"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
)

// clientWithoutHooks is a client whose Query and Exec run no hooks.
type clientWithoutHooks struct{ *Adapter }

// WithoutHooks returns a client for statements about the state of the app, which plugins
// must neither see nor change. Only Query and Exec differ from those of the adapter.
func (d *Adapter) WithoutHooks() db.Client { return &clientWithoutHooks{d} }

func (c *clientWithoutHooks) Query(ctx context.Context, query string, args ...any) ([]*entity.Entity, error) {
	return driverQuery(c.driver, ctx, query, args)
}

func (c *clientWithoutHooks) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return driverExec(c.driver, ctx, query, args)
}
