package roleservice

import (
	"context"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/google/uuid"
)

// Delete deletes a role and its permissions.
func (rs *RoleService) Delete(c fs.Context, _ any) (any, error) {
	id, err := uuid.Parse(c.Arg("id"))
	if err != nil {
		return nil, errors.BadRequest("Invalid role ID")
	}

	// Fetch the role first to check if it's a system role
	role, err := db.Builder[*fs.Role](rs.DB()).Where(db.EQ("id", id)).First(c)
	if db.IsNotFound(err) {
		// An earlier request can have deleted the role without a new cache. API keys would
		// keep its access.
		if cacheErr := rs.UpdateCache(c); cacheErr != nil {
			return nil, cacheErr
		}
		return nil, errors.NotFound().Wrap(err)
	}
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}

	if role.System {
		return nil, errors.BadRequest("Can't delete default roles")
	}

	if err := checkRootRole(c, role); err != nil {
		return nil, err
	}

	affected := 0
	if err := db.WithTx(rs.DB(), c, func(tx db.Client) (err error) {
		if err = lockRole(c, tx, id); err != nil {
			return err
		}

		// The database refuses to delete a role that still has permissions.
		if _, err = db.Delete[*fs.Permission](c, tx, []*db.Predicate{db.EQ("role_id", id)}); err != nil {
			return err
		}

		affected, err = db.Delete[*fs.Role](c, tx, []*db.Predicate{db.EQ("id", id)})
		return err
	}); err != nil {
		return nil, err
	}

	return affected, rs.UpdateCache(c)
}

// lockRole makes other changes of the role wait until the transaction ends. It has to be
// the first statement: MariaDB refuses to change what was changed after the first query.
func lockRole(ctx context.Context, tx db.Client, id uuid.UUID) error {
	roleSchema, err := tx.SchemaBuilder().Schema("role")
	if err != nil {
		return err
	}

	// SQLite has no SELECT ... FOR UPDATE, but every database locks an updated row.
	builder := sql.Dialect(tx.Dialect())
	query, args := builder.Update(roleSchema.Namespace).
		Set("name", sql.ExprFunc(func(b *sql.Builder) { b.Ident("name") })).
		Where(sql.EQ("id", id)).
		Query()
	if tx.Dialect() == dialect.Postgres {
		// The lock of an update does not hold back new permissions here.
		query, args = builder.Select("id").From(sql.Table(roleSchema.Namespace)).
			Where(sql.EQ("id", id)).ForUpdate().Query()
	}
	_, err = tx.Exec(ctx, query, args...)

	return err
}
