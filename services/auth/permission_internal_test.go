package authservice

import (
	"testing"

	"github.com/fastschema/fastschema/fs"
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
	service, _ := newSecurityTestService(t, nil)
	role := service.Roles()[0]
	for i := range permissions {
		// The database can return the permissions in any order.
		role.Permissions = append(append([]*fs.Permission{}, permissions[i:]...), permissions[:i]...)
		for resource, allowed := range want {
			got := service.AuthUserCan(newSecurityTestContext(), &fs.User{Roles: []*fs.Role{role}}, resource)
			assert.Equal(t, allowed, got, "%s, order %d", resource, i)
		}
	}
}
