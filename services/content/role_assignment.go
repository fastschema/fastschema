package contentservice

import (
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
)

// checkRoleAssignment only lets root users change which users hold which roles.
// Otherwise the permission to edit users or roles would include every other
// permission. Roles can be delegated with the permissions of the role service.
func (cs *ContentService) checkRoleAssignment(c fs.Context, s *schema.Schema, data *entity.Entity) error {
	if data == nil || c.User().IsRoot() || !cs.changesRoleAssignment(s, data) {
		return nil
	}

	return errors.Forbidden("Only root users can change role assignments")
}

func (cs *ContentService) changesRoleAssignment(s *schema.Schema, data *entity.Entity) bool {
	var relationName string
	switch s.Name {
	case "user":
		relationName = "roles"
	case "role":
		relationName = "users"
	default:
		return s.IsJunctionSchema && s.Name == cs.roleJunctionName()
	}

	// Setting a relation to null (or to an empty array, which is decoded as
	// null) changes nothing.
	if data.Get(relationName) != nil {
		return true
	}

	for _, block := range []string{"$set", "$add", "$clear"} {
		if fields, ok := data.Get(block).(*entity.Entity); ok {
			if value, exists := fields.Data().Get(relationName); exists && (value != nil || block == "$clear") {
				return true
			}
		}
	}

	return false
}

// roleJunctionName returns the name of the junction schema between users and roles.
func (cs *ContentService) roleJunctionName() string {
	userSchema, err := cs.DB().SchemaBuilder().Schema("user")
	if err != nil {
		return ""
	}

	if roles := userSchema.Field("roles"); roles != nil && roles.Relation != nil {
		return roles.Relation.JunctionTable
	}

	return ""
}
