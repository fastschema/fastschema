package roleservice

import (
	"context"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/schema"
)

// The hooks below cover the changes of roles and permissions that do not use the
// role service, such as the content API and the code of an app.

// CheckCreateHook refuses empty names of roles and invalid rules. The roles could not be
// loaded with such a rule.
func (rs *RoleService) CheckCreateHook(_ context.Context, s *schema.Schema, data *entity.Entity) error {
	if data == nil {
		return nil
	}

	switch s.Name {
	case "role":
		if err := checkNameNotEmpty(data); err != nil {
			return err
		}
		return checkRule(data)
	case "permission":
		return checkRules(data, "value", func(value string) error {
			return (&fs.Permission{Value: value}).Compile()
		})
	}

	return nil
}

// CheckUpdateHook is CheckCreateHook for updates.
func (rs *RoleService) CheckUpdateHook(
	ctx context.Context,
	s *schema.Schema,
	_ *[]*db.Predicate,
	data *entity.Entity,
) error {
	return rs.CheckCreateHook(ctx, s, data)
}

// CacheCreateHook loads the cached roles again.
func (rs *RoleService) CacheCreateHook(ctx context.Context, s *schema.Schema, _ *entity.Entity, _ any) error {
	rs.refreshCache(ctx, s)
	return nil
}

// CacheUpdateHook loads the cached roles again.
func (rs *RoleService) CacheUpdateHook(
	ctx context.Context,
	s *schema.Schema,
	_ *[]*db.Predicate,
	_ *entity.Entity,
	_ []*entity.Entity,
	_ int,
) error {
	rs.refreshCache(ctx, s)
	return nil
}

// CacheDeleteHook loads the cached roles again.
func (rs *RoleService) CacheDeleteHook(
	ctx context.Context,
	s *schema.Schema,
	_ *[]*db.Predicate,
	_ []*entity.Entity,
	_ int,
) error {
	rs.refreshCache(ctx, s)
	return nil
}

type cacheKey struct{}

func (rs *RoleService) refreshCache(ctx context.Context, s *schema.Schema) {
	if s.Name != "role" && s.Name != "permission" {
		return
	}

	db.AfterCommitOnce(ctx, cacheKey{}, func() {
		// The change is stored, so it counts even if the client is gone.
		if err := rs.UpdateCache(context.WithoutCancel(ctx)); err != nil && rs.logger != nil {
			rs.logger().Errorf("failed to update the cached roles: %v", err)
		}
	})
}
