package roleservice

import (
	"context"
	"fmt"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
)

func (rs *RoleService) Update(c fs.Context, _ any) (_ *fs.Role, err error) {
	id, err := uuid.Parse(c.Arg("id"))
	if err != nil {
		return nil, errors.BadRequest("Invalid role ID")
	}
	updateRoleData, err := c.Payload()
	if err != nil {
		return nil, errors.BadRequest(err.Error())
	}
	if updateRoleData == nil {
		return nil, errors.BadRequest("The request has no body")
	}
	if err := checkNameIsText(updateRoleData); err != nil {
		return nil, err
	}
	if err := checkSetsRoot(c, updateRoleData); err != nil {
		return nil, err
	}

	role, err := db.Builder[*fs.Role](rs.DB()).Where(db.EQ("id", id)).First(c)
	if err != nil {
		e := utils.If(db.IsNotFound(err), errors.NotFound, errors.InternalServerError)
		return nil, e().Wrap(err)
	}
	if err := checkRootRole(c, role); err != nil {
		return nil, err
	}
	if err := checkRoleFlags(role, updateRoleData); err != nil {
		return nil, err
	}

	return rs.UpdateRole(c, id, updateRoleData)
}

// checkNameIsText refuses a name of another type, which the database would change to a text.
func checkNameIsText(data *entity.Entity) error {
	blocks := []*entity.Entity{data}
	for _, name := range []string{"$set", "$add"} {
		if block, ok := data.Get(name).(*entity.Entity); ok {
			blocks = append(blocks, block)
		}
	}
	for _, block := range blocks {
		if value := block.Get("name"); value != nil {
			if _, isText := value.(string); !isText {
				return errors.BadRequest("The name of a role must be a text")
			}
		}
	}

	return nil
}

func (rs *RoleService) UpdateRole(
	c context.Context,
	id uuid.UUID,
	updateRoleData *entity.Entity,
) (_ *fs.Role, err error) {
	tx, err := rs.DB().Tx(c)
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}

	defer func() {
		if err != nil {
			err = fmt.Errorf("role update error: %w, rollback error: %w", err, tx.Rollback())
			return
		}

		if err = tx.Commit(); err != nil {
			err = fmt.Errorf("commit error: %w, rollback error: %w", err, tx.Rollback())
			err = errors.InternalServerError().Wrap(err)
			return
		}

		err = rs.UpdateCache(c)
	}()

	if err := updateRoleData.SetID(id); err != nil {
		return nil, errors.BadRequest(err.Error())
	}
	existingRole, err := db.Builder[*fs.Role](tx).
		Where(db.EQ("id", id)).
		Select("permissions").
		First(c)
	if err != nil {
		e := utils.If(db.IsNotFound(err), errors.NotFound, errors.InternalServerError)
		return nil, e().Wrap(err)
	}

	// System roles are identified by name; renaming them breaks name-based resolution at runtime.
	if existingRole.System {
		names := []string{updateRoleData.GetString("name")}
		if set, ok := updateRoleData.Get("$set").(*entity.Entity); ok {
			names = append(names, set.GetString("name"))
		}
		for _, name := range names {
			if name != "" && name != existingRole.Name {
				return nil, errors.BadRequest("Can't rename default roles")
			}
		}
	}

	if err := updateRolePermissions(
		c,
		existingRole,
		updateRoleData,
		tx,
	); err != nil {
		return nil, err
	}

	if err := checkRule(updateRoleData); err != nil {
		return nil, err
	}

	if _, err := db.Update[*fs.Role](c, tx, updateRoleData, []*db.Predicate{db.EQ("id", id)}); err != nil {
		return nil, saveError(err)
	}

	return db.Builder[*fs.Role](tx).
		Where(db.EQ("id", id)).
		Select("permissions").
		First(c)
}
