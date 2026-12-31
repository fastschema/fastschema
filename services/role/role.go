package roleservice

import (
	"context"
	"fmt"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
)

type AppLike interface {
	DB() db.Client
	Key() string
	UpdateCache(ctx context.Context) error
}

type RoleService struct {
	DB          func() db.Client
	AppKey      func() string
	UpdateCache func(context.Context) error
	logger      func() logger.Logger // nil if the app has none
}

func New(app AppLike) *RoleService {
	service := &RoleService{
		DB:          app.DB,
		AppKey:      app.Key,
		UpdateCache: app.UpdateCache,
	}
	if app, ok := app.(interface{ Logger() logger.Logger }); ok {
		service.logger = app.Logger
	}

	return service
}

func (rs *RoleService) CreateResource(api *fs.Resource) {
	api.Group("role").
		Add(fs.NewResource("list", rs.List, &fs.Meta{Get: "/"})).
		Add(fs.NewResource("export", rs.Export, &fs.Meta{Get: "/export"})). // Must be before /:id
		Add(fs.NewResource("detail", rs.Detail, &fs.Meta{
			Get:  "/:id",
			Args: fs.Args{"id": fs.CreateArg(fs.TypeUUID, "The role ID")},
		})).
		Add(fs.NewResource("create", rs.Create, &fs.Meta{Post: "/"})).
		Add(fs.NewResource("update", rs.Update, &fs.Meta{
			Put:  "/:id",
			Args: fs.Args{"id": fs.CreateArg(fs.TypeUUID, "The role ID")},
		})).
		Add(fs.NewResource("delete", rs.Delete, &fs.Meta{
			Delete: "/:id",
			Args:   fs.Args{"id": fs.CreateArg(fs.TypeUUID, "The role ID")},
		}))
}

// checkRule returns an error if the rule of a new or updated role is invalid.
func checkRule(data *entity.Entity) error {
	return checkRules(data, "rule", func(rule string) error {
		return (&fs.Role{Rule: rule}).Compile()
	})
}

func checkRules(data *entity.Entity, field string, compile func(rule string) error) error {
	rules := []any{data.Get(field)}
	for _, name := range []string{"$set", "$add"} {
		if block, ok := data.Get(name).(*entity.Entity); ok {
			rules = append(rules, block.Get(field))
		}
	}

	for _, rule := range rules {
		if rule == nil {
			continue
		}

		value, ok := rule.(string)
		if !ok {
			return errors.BadRequest("%s must be a string", field)
		}

		if err := compile(value); err != nil {
			return errors.BadRequest("invalid rule: %s", err.Error())
		}
	}

	return nil
}

// saveError returns the error for a role or a permission that can't be saved.
func saveError(err error) error {
	if invalid := schema.AsValidationError(err); invalid != nil {
		return invalid
	}

	return errors.InternalServerError().Wrap(err)
}

func updateRolePermissions(
	ctx context.Context,
	existingRole *fs.Role,
	updateRoleData *entity.Entity,
	tx db.Client,
) error {
	currentPermissionsNames := utils.Map(existingRole.Permissions, func(p *fs.Permission) string {
		return p.Resource
	})

	updated, added, removed, err := getPermissionsUpdate(currentPermissionsNames, updateRoleData)
	if err != nil {
		return err
	}

	// Update permissions
	for _, permission := range updated {
		permissionEntity := entity.New().
			Set("value", permission.Value).
			Set("modifier", permission.Modifier)
		if _, err := db.Update[*fs.Permission](ctx, tx, permissionEntity, []*db.Predicate{
			db.EQ("role_id", existingRole.ID),
			db.EQ("resource", permission.Resource),
		}); err != nil {
			return saveError(err)
		}
	}

	// Create new permissions
	for _, permission := range added {
		permissionEntity := entity.New().
			Set("resource", permission.Resource).
			Set("value", permission.Value).
			Set("modifier", permission.Modifier).
			Set("role_id", existingRole.ID)

		if _, err := db.Create[*fs.Permission](ctx, tx, permissionEntity); err != nil {
			return saveError(err)
		}
	}

	// Remove permissions
	removedPermissionsNames := utils.Map(removed, func(p string) any {
		return p
	})
	if _, err := db.Delete[*fs.Permission](ctx, tx, []*db.Predicate{db.And(
		db.EQ("role_id", existingRole.ID),
		db.In("resource", removedPermissionsNames),
	)}); err != nil {
		return errors.InternalServerError().Wrap(err)
	}

	return nil
}

func getPermissionsUpdate(
	currentRolePermissions []string,
	updateRoleData *entity.Entity,
) ([]*fs.Permission, []*fs.Permission, []string, error) {
	permissionsListData, exists := updateRoleData.Data().Get("permissions")
	if !exists {
		return nil, nil, nil, nil
	}

	updateRoleData.Delete("permissions")
	permissionsList, _ := permissionsListData.([]*fs.Permission)
	permissionsListEntities, _ := permissionsListData.([]*entity.Entity)

	updatePermissions := []*fs.Permission{}
	addedPermissions := []*fs.Permission{}
	removedPermissions := []string{}

	if len(permissionsList) == 0 && len(permissionsListEntities) > 0 {
		for _, permission := range permissionsListEntities {
			value := permission.GetString("value", "allow")
			value = utils.If(value == "", "allow", value)
			permissionsList = append(permissionsList, &fs.Permission{
				Resource: permission.GetString("resource"),
				Value:    value,
				Modifier: permission.GetString("modifier", ""),
			})
		}
	}

	permissionsNames := utils.Map(permissionsList, func(p *fs.Permission) string {
		return p.Resource
	})

	for _, permission := range permissionsList {
		if err := permission.Compile(); err != nil {
			return nil, nil, nil, errors.BadRequest(
				fmt.Sprintf(
					"error compiling permission rule for %s: %s",
					permission.Resource,
					err.Error(),
				),
			)
		}

		if !utils.Contains(currentRolePermissions, permission.Resource) {
			addedPermissions = append(addedPermissions, permission)
		} else {
			updatePermissions = append(updatePermissions, permission)
		}
	}

	for _, permission := range currentRolePermissions {
		if !utils.Contains(permissionsNames, permission) {
			removedPermissions = append(removedPermissions, permission)
		}
	}

	return updatePermissions, addedPermissions, removedPermissions, nil
}
