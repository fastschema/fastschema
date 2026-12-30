package roleservice

import (
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
)

// checkRuleAccess checks if the user of the request may write the rules in the data
// of a new or updated role. Rules can use the database without the permissions of a
// user, so only a root user may create, change or remove them. The role is nil if it
// is new, and needs its permissions otherwise.
func checkRuleAccess(c fs.Context, role *fs.Role, data *entity.Entity) error {
	if data == nil || c.User().IsRoot() {
		return nil
	}

	if role == nil {
		role = &fs.Role{}
	}

	if changesRule(role.Rule, data) {
		return errors.Forbidden("Only root users can change the rule of a role")
	}

	// A block has the IDs of permissions, which can belong to other roles.
	for _, name := range []string{"$set", "$add", "$clear"} {
		if block, ok := data.Get(name).(*entity.Entity); ok && block.Get("permissions") != nil {
			return errors.Forbidden("Only root users can use %s for the permissions of a role", name)
		}
	}

	currentValues := make(map[string]string, len(role.Permissions))
	for _, permission := range role.Permissions {
		currentValues[permission.Resource] = permission.Value
	}

	permissions, _ := data.Get("permissions").([]*entity.Entity)
	for _, permission := range permissions {
		resource, value := permission.GetString("resource"), permission.GetString("value", "allow")
		current := currentValues[resource]
		if value != current && (isPermissionRule(value) || isPermissionRule(current)) {
			return errors.Forbidden("Only root users can change the rule of the permission %s", resource)
		}
	}

	return nil
}

// changesRule reports whether the data of a role changes its rule in any block. Null
// removes the rule.
func changesRule(current string, data *entity.Entity) bool {
	blocks := []*entity.Entity{data}
	for _, name := range []string{"$set", "$add"} {
		if block, ok := data.Get(name).(*entity.Entity); ok {
			blocks = append(blocks, block)
		}
	}

	for _, block := range blocks {
		value, exists := block.Data().Get("rule")
		if rule, ok := value.(string); exists && (rule != current || (!ok && value != nil)) {
			return true
		}
	}

	if block, ok := data.Get("$clear").(*entity.Entity); ok && current != "" {
		_, exists := block.Data().Get("rule")
		return exists
	}

	return false
}

func isPermissionRule(value string) bool {
	return !utils.Contains([]string{"", fs.PermissionTypeAllow.String(), fs.PermissionTypeDeny.String()}, value)
}
