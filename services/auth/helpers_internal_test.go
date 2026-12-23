package authservice

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
	"github.com/golang-jwt/jwt/v4"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const securityTestKey = "0123456789abcdef0123456789abcdef"

type securityTestContext struct {
	fs.Context
	context context.Context
	locals  map[string]any
	user    *fs.User
}

func newSecurityTestContext() *securityTestContext {
	return &securityTestContext{context: context.Background(), locals: map[string]any{}}
}

func (c *securityTestContext) Done() <-chan struct{}           { return nil }
func (c *securityTestContext) Err() error                      { return nil }
func (c *securityTestContext) Logger() logger.Logger           { return logger.CreateMockLogger(true) }
func (c *securityTestContext) IP() string                      { return "127.0.0.1" }
func (c *securityTestContext) Arg(string, ...string) string    { return "" }
func (c *securityTestContext) Header(string, ...string) string { return "" }
func (c *securityTestContext) User() *fs.User                  { return c.user }
func (c *securityTestContext) Local(key string, values ...any) any {
	if len(values) > 0 {
		c.locals[key] = values[0]
	}
	return c.locals[key]
}

func (c *securityTestContext) Value(key any) any {
	if name, ok := key.(string); ok && c.locals[name] != nil {
		return c.locals[name]
	}
	return c.context.Value(key)
}

// newSecurityTestService creates a service with the hooks of the app.
func newSecurityTestService(tb testing.TB, config *fs.AuthConfig) (*AuthService, db.Client) {
	tb.Helper()
	if config == nil {
		config = &fs.AuthConfig{}
	}
	sb, err := schema.NewBuilderFromDir(tb.TempDir(), fs.SystemSchemaTypes...)
	require.NoError(tb, err)
	hooks := &db.Hooks{}
	client, err := entdbadapter.NewClient(&db.Config{
		Driver:       "sqlite",
		Name:         filepath.Join(tb.TempDir(), "test.db"),
		MigrationDir: tb.TempDir(),
		Logger:       logger.CreateMockLogger(true),
		Hooks:        func() *db.Hooks { return hooks },
	}, sb)
	require.NoError(tb, err)
	tb.Cleanup(func() { require.NoError(tb, client.Close()) })

	roles := []*fs.Role{}
	for _, name := range []string{fs.RoleUser.Name, fs.RoleGuest.Name} {
		role, err := db.Create[*fs.Role](context.Background(), client, entity.New().Set("name", name))
		require.NoError(tb, err)
		roles = append(roles, role)
	}

	service := &AuthService{
		DB:                  func() db.Client { return client },
		AppKey:              func() string { return securityTestKey },
		AppConfig:           func() *fs.Config { return &fs.Config{AuthConfig: config} },
		Roles:               func() []*fs.Role { return roles },
		JwtCustomClaimsFunc: func() fs.JwtCustomClaimsFunc { return nil },
		otcStore:            newOTCStore(),
		tokenChecks:         &tokenChecks{},
	}
	hooks.PreDBUpdate = append(hooks.PreDBUpdate, service.PasswordChangeHook)
	hooks.PostDBUpdate = append(hooks.PostDBUpdate, service.TokenUpdateHook)
	hooks.PostDBDelete = append(hooks.PostDBDelete, service.TokenDeleteHook)
	return service, client
}

func newSecurityTestUser(tb testing.TB, service *AuthService, name string) *fs.User {
	tb.Helper()
	id := uuid.New()
	_, err := db.Create[*fs.User](context.Background(), service.DB(), entity.New(id).
		Set("username", name).Set("email", name+"@site.local").Set("password", "old password").
		Set("provider", "local").Set("active", true).
		Set("roles", []*entity.Entity{entity.New(service.Roles()[0].ID)}))
	require.NoError(tb, err)
	return &fs.User{ID: id, Username: name, Active: true, Roles: service.Roles()[:1]}
}

func parseClaims(tb testing.TB, token string) *fs.UserJwtClaims {
	tb.Helper()
	claims := &fs.UserJwtClaims{}
	_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return []byte(securityTestKey), nil })
	require.NoError(tb, err)
	return claims
}
