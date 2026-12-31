package roleservice

import (
	"fmt"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
)

func (rs *RoleService) Create(c fs.Context, _ any) (_ *fs.Role, err error) {
	payload, err := c.Payload()
	if err != nil {
		return nil, errors.InvalidBody(err)
	}
	if payload == nil {
		return nil, errors.BadRequest("The request has no body")
	}
	if payload.Get("name") == nil {
		return nil, errors.BadRequest("The name of a role must not be empty")
	}
	if err := checkName(payload); err != nil {
		return nil, err
	}
	if err := checkSetsRoot(c, payload); err != nil {
		return nil, err
	}
	if err := checkRuleAccess(c, nil, payload); err != nil {
		return nil, err
	}

	// The app does not start with an invalid rule in the database.
	if err := checkRule(payload); err != nil {
		return nil, err
	}

	rolePermissions := []*entity.Entity{}
	var ok bool
	if rp := payload.Get("permissions"); rp != nil {
		if rolePermissions, ok = rp.([]*entity.Entity); !ok {
			return nil, errors.BadRequest("permissions must be an array of entities")
		}
	}

	tx, err := rs.DB().Tx(c)
	if err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}

	// Register tx finalization before the first write so every error path
	// (including the unique-name violation below) rolls back the open tx.
	defer func() {
		if err != nil {
			err = fmt.Errorf("role create error: %w, rollback error: %w", err, tx.Rollback())
			return
		}

		if err = tx.Commit(); err != nil {
			err = fmt.Errorf("commit error: %w, rollback error: %w", err, tx.Rollback())
			err = errors.InternalServerError().Wrap(err)
			return
		}

		err = rs.UpdateCache(c)
	}()

	createRoleData := payload.Delete("permissions")
	createdRole, err := db.Create[*fs.Role](c, tx, createRoleData)
	if err != nil {
		if invalid := schema.AsValidationError(err); invalid != nil {
			return nil, invalid
		}
		// Wrap duplicate-name DB error with a user-visible message instead of a raw 500.
		if strings.Contains(strings.ToLower(err.Error()), "unique") ||
			strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			return nil, errors.BadRequest("role name already exists")
		}
		return nil, errors.InternalServerError().Wrap(err)
	}

	updateRoleData := entity.New(createdRole.ID).Set("permissions", rolePermissions)
	existingRole, err := db.Builder[*fs.Role](tx).
		Where(db.EQ("id", createdRole.ID)).
		Select("permissions").
		First(c)
	if err != nil {
		e := utils.If(db.IsNotFound(err), errors.NotFound, errors.InternalServerError)
		return nil, e().Wrap(err)
	}

	if err := updateRolePermissions(
		c,
		existingRole,
		updateRoleData,
		tx,
	); err != nil {
		return nil, err
	}

	if _, err := db.Update[*fs.Role](c, tx, updateRoleData, []*db.Predicate{db.EQ("id", createdRole.ID)}); err != nil {
		return nil, saveError(err)
	}

	return db.Builder[*fs.Role](tx).
		Where(db.EQ("id", createdRole.ID)).
		Select("permissions").
		First(c)
}
