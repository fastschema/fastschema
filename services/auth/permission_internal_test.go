package authservice

import (
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

func TestMostSpecificPermissionWins(t *testing.T) {
	permissions := []*fs.Permission{
		{Resource: "api.*", Value: "deny"},
		{Resource: "api.content.*", Value: "allow"},
		{Resource: "api.content.user.*", Value: "deny"},
		{Resource: "api.content.user.detail", Value: "allow"},
	}
	want := map[string]bool{
		"api.schema.list":         false,
		"api.content.blog.list":   true,
		"api.content.user.list":   false,
		"api.content.user.detail": true,
	}
	role := &fs.Role{ID: uuid.New()}
	service := &AuthService{Roles: func() []*fs.Role { return []*fs.Role{role} }}
	for i := range permissions {
		// The database can return the permissions in any order.
		role.Permissions = append(append([]*fs.Permission{}, permissions[i:]...), permissions[:i]...)
		for resource, allowed := range want {
			got := service.GetPermission(role.ID, resource)
			assert.Equal(t, allowed, got.IsAllowed(), "%s, order %d", resource, i)
		}
	}
}
