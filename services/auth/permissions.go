package authservice

import (
	"iter"

	"github.com/fastschema/fastschema/fs"
)

// permissions returns the permissions of the roles of a user for a resource that are not
// denied. They can still have a rule. The rules of the roles are not checked either: they come
// after the permission, because they can use the database.
func (as *AuthService) permissions(user *fs.User, resourceID string) iter.Seq2[*fs.Role, *fs.Permission] {
	return func(yield func(*fs.Role, *fs.Permission) bool) {
		for _, role := range user.Roles {
			permission := as.GetPermission(role.ID, resourceID)
			if permission != nil && !permission.IsDenied() && !yield(role, permission) {
				return
			}
		}
	}
}

// UserMayUse reports whether a user has a permission for a resource, without the rules that
// AuthUserCan checks for a request. It is conditional if every permission depends on a rule.
// This is only good enough to describe what a user can do.
func (as *AuthService) UserMayUse(user *fs.User, resourceID string) (allowed, conditional bool) {
	if user.IsRoot() {
		return true, false
	}

	for role, permission := range as.permissions(user, resourceID) {
		if role.Rule == "" && permission.IsAllowed() {
			return true, false
		}
		allowed, conditional = true, true
	}

	return allowed, conditional
}
