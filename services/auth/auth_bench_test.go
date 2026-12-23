package authservice

import (
	"context"
	"fmt"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/require"
)

// benchmarkRoles gives the first role of the service many permissions, like an app
// with 40 schemas has. The permission of the last schema has a rule.
func benchmarkRoles(b *testing.B, service *AuthService, roleRule string) *fs.User {
	b.Helper()
	role := service.Roles()[0]
	role.Rule = roleRule
	require.NoError(b, role.Compile())
	for i := range 40 {
		for _, action := range []string{"list", "detail", "create", "update", "delete"} {
			permission := &fs.Permission{Resource: fmt.Sprintf("api.content.schema%d.%s", i, action), Value: "allow"}
			if i == 39 {
				permission.Value = "$context.User().Active"
			}
			require.NoError(b, permission.Compile())
			role.Permissions = append(role.Permissions, permission)
		}
	}

	return &fs.User{Active: true, Roles: []*fs.Role{role}}
}

func BenchmarkAuthUserCan(b *testing.B) {
	service, _ := newSecurityTestService(b, nil)
	user := benchmarkRoles(b, service, "$context.User().Active")
	ctx := newSecurityTestContext()
	ctx.user = user

	for name, bench := range map[string]struct {
		resource string
		allowed  bool
	}{
		"allow":         {"api.content.schema20.list", true},
		"allow by rule": {"api.content.schema39.list", true},
		"no permission": {"api.content.other.list", false},
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if service.AuthUserCan(ctx, user, bench.resource) != bench.allowed {
					b.Fatal("wrong result")
				}
			}
		})
	}
}

// BenchmarkCheckToken measures the check of the access token of a request.
func BenchmarkCheckToken(b *testing.B) {
	for name, ttl := range map[string]int{"cached": 3600, "from the database": -1} {
		b.Run(name, func(b *testing.B) {
			service, _ := newSecurityTestService(b, &fs.AuthConfig{TokenCheckCache: ttl})
			user := newSecurityTestUser(b, service, "user")
			tokens, err := service.GenerateJWTTokens(newSecurityTestContext(), user)
			require.NoError(b, err)
			claims := parseClaims(b, tokens.AccessToken)
			b.ReportAllocs()
			for b.Loop() {
				check, err := service.checkToken(context.Background(), claims)
				if err != nil || check.state != tokenValid {
					b.Fatal("token is not valid", err)
				}
			}
		})
	}
}
