package authservice_test

import (
	"context"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/jwt"
	rr "github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	as "github.com/fastschema/fastschema/services/auth"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

type testApp struct {
	sb            *schema.Builder
	db            db.Client
	authProviders map[string]fs.AuthProvider
	resources     *fs.ResourcesManager
	restResolver  *rr.RestfulResolver
	authService   *as.AuthService

	adminUser          *fs.User
	normalUser         *fs.User
	inactiveUser       *fs.User
	seniorityUser      *fs.User
	notFoundUser       *fs.User
	adminToken         string
	normalUserToken    string
	inactiveUserToken  string
	seniorityUserToken string
	notFoundUserToken  string
}

func (s testApp) JwtCustomClaimsFunc() fs.JwtCustomClaimsFunc {
	return nil
}

func (s testApp) DB() db.Client {
	return s.db
}

// testAppKey is a valid 32-byte AES-256 key, matching production where APP_KEY
// is generated as RandomString(32). The signed auth carrier (AES-GCM) requires
// a valid key length, so the test key cannot be a short string.
const testAppKey = "0123456789abcdef0123456789abcdef"

func (s testApp) Key() string {
	return testAppKey
}

func (s testApp) Config() *fs.Config {
	return &fs.Config{
		AppKey: testAppKey,
		AuthConfig: &fs.AuthConfig{
			EnableRefreshToken: false,
		},
	}
}

func (s testApp) Roles() []*fs.Role {
	roles := utils.Must(db.Builder[*fs.Role](s.db).Select(
		"id",
		"name",
		"description",
		"root",
		"rule",
		"permissions",
		entity.FieldCreatedAt,
		entity.FieldUpdatedAt,
		entity.FieldDeletedAt,
	).Get(context.Background()))

	for _, role := range roles {
		utils.Must("", role.Compile())

		for _, permission := range role.Permissions {
			utils.Must("", permission.Compile())
		}
	}

	return roles
}

func (s testApp) GetAuthProvider(name string) fs.AuthProvider {
	return s.authProviders[name]
}

func (s testApp) Mailer(names ...string) fs.Mailer {
	return nil
}

type testAuthProvider struct{}

func (t testAuthProvider) Name() string {
	return "testauthprovider"
}

func (t testAuthProvider) Login(c fs.Context) (any, error) {
	// Echo the injected state carrier into the redirect, mimicking a real
	// provider's AuthCodeURL so the callback flow can round-trip it.
	state := c.Arg("auth_state")
	return c.Redirect("http://auth.example.local?callback=http://localhost:8000/auth/testauthprovider/callback&state=" + url.QueryEscape(state)), nil
}

func (t testAuthProvider) Callback(c fs.Context) (*fs.User, error) {
	shouldError := c.Arg("error")
	if shouldError != "" {
		return nil, errors.InternalServerError("error")
	}

	if c.Arg("niluser") != "" {
		return nil, nil
	}

	return &fs.User{
		Provider:         "testauthprovider",
		ProviderID:       "123",
		ProviderUsername: "testuser",
		Username:         "testuser",
		Email:            "testuser@example.local",
	}, nil
}

func (t testAuthProvider) VerifyIDToken(c fs.Context, p fs.IDToken) (*fs.User, error) {
	return nil, nil
}

func createTestApp(t *testing.T) *testApp {
	schemaDir := utils.Must(os.MkdirTemp("", "schemas"))
	utils.WriteFile(schemaDir+"/blog.json", `{
		"name": "blog",
		"namespace": "blogs",
		"label_field": "name",
		"fields": [
			{
				"type": "string",
				"name": "name",
				"label": "Name",
				"sortable": true
			}
		]
	}`)
	migrationDir := utils.Must(os.MkdirTemp("", "migrations"))
	sb := utils.Must(schema.NewBuilderFromDir(schemaDir, fs.SystemSchemaTypes...))
	dbc := utils.Must(entdbadapter.NewTestClient(migrationDir, sb))

	roleModel := utils.Must(dbc.Model("role"))
	userModel := utils.Must(dbc.Model("user"))
	seniorityRole := &fs.Role{
		ID:   uuid.MustParse("00000000-0000-0000-0000-000000000004"),
		Name: "seniority",
		Root: false,
		Rule: `let userId = $context.User().ID;
		let foundUsers = $db.Query($context, "SELECT created_at FROM users WHERE id = ?", userId);
		foundUsers[0].Get("created_at") < date("2023-01-01")
		`,
	}
	appRoles := []*fs.Role{
		fs.RoleAdmin,
		fs.RoleUser,
		fs.RoleGuest,
		seniorityRole,
	}

	roleIDMap := make(map[string]uuid.UUID)
	for _, r := range appRoles {
		roleID := utils.Must(roleModel.Create(context.Background(), entity.New().
			Set("name", r.Name).
			Set("root", r.Root).
			Set("system", r.System).
			Set("rule", r.Rule),
		))
		roleIDMap[r.Name] = roleID.(uuid.UUID)
	}

	// Set global role IDs so that JWT claims and other code can reference them correctly
	fs.RoleAdmin.ID = roleIDMap[fs.RoleAdmin.Name]
	fs.RoleUser.ID = roleIDMap[fs.RoleUser.Name]
	fs.RoleGuest.ID = roleIDMap[fs.RoleGuest.Name]
	seniorityRole.ID = roleIDMap[seniorityRole.Name]

	adminUserID := utils.Must(userModel.Create(context.Background(), entity.New().
		Set("username", "adminuser").
		Set("password", "adminuser").
		Set("provider", "local").
		Set("active", true).
		Set("roles", []*entity.Entity{entity.New(roleIDMap[fs.RoleAdmin.Name])}),
	)).(uuid.UUID)

	normalUserID := utils.Must(userModel.Create(context.Background(), entity.New().
		Set("username", "normaluser").
		Set("password", "normaluser").
		Set("provider", "local").
		Set("active", true).
		Set("roles", []*entity.Entity{entity.New(roleIDMap[fs.RoleUser.Name])}),
	)).(uuid.UUID)

	inactiveUserID := utils.Must(userModel.Create(context.Background(), entity.New().
		Set("username", "inactiveuser").
		Set("password", "inactiveuser").
		Set("provider", "local").
		Set("active", false).
		Set("roles", []*entity.Entity{entity.New(roleIDMap[fs.RoleUser.Name])}),
	)).(uuid.UUID)

	seniorityUserID := utils.Must(userModel.Create(context.Background(), entity.New().
		Set("username", "seniorityuser").
		Set("password", "seniorityuser").
		Set("provider", "local").
		Set("active", true).
		Set("roles", []*entity.Entity{entity.New(roleIDMap[seniorityRole.Name])}),
	)).(uuid.UUID)

	// There are three resources in this test: content.list, content.detail and content.meta
	// We set role user to have permission to "allow" for content.list but, "deny" for content.detail
	// And no permission set for content.meta
	// We expect that user with role user should have access to content.list but not content.detail and content.meta
	permissionModel := utils.Must(dbc.Model("permission"))

	// Role user should have access to api.content.blog.list
	utils.Must(permissionModel.Create(context.Background(), entity.New().
		Set("resource", "api.content.blog.list").
		Set("value", fs.PermissionTypeAllow.String()).
		Set("role_id", roleIDMap[fs.RoleUser.Name]),
	))

	// Role user should not have access to api.content.blog.detail
	utils.Must(permissionModel.Create(context.Background(), entity.New().
		Set("resource", "api.content.blog.detail").
		Set("value", fs.PermissionTypeDeny.String()).
		Set("role_id", roleIDMap[fs.RoleUser.Name]),
	))

	// Role seniority should have access to api.content.blog.list
	utils.Must(permissionModel.Create(context.Background(), entity.New().
		Set("resource", "api.content.blog.list").
		Set("value", fs.PermissionTypeAllow.String()).
		Set("role_id", roleIDMap[seniorityRole.Name]),
	))

	// Realtime permissions for role user
	// Role user should have access to api.realtime.content.blog.list
	utils.Must(permissionModel.Create(context.Background(), entity.New().
		Set("resource", "api.realtime.content.blog.list").
		Set("value", fs.PermissionTypeAllow.String()).
		Set("role_id", roleIDMap[fs.RoleUser.Name]),
	))

	// Role user should not have access to api.realtime.content.blog.update
	utils.Must(permissionModel.Create(context.Background(), entity.New().
		Set("resource", "api.realtime.content.blog.update").
		Set("value", fs.PermissionTypeDeny.String()).
		Set("role_id", roleIDMap[fs.RoleUser.Name]),
	))

	localProvider := utils.Must(auth.NewLocalAuthProvider(fs.Map{}, ""))
	testApp := &testApp{
		sb: sb,
		db: dbc,
		authProviders: map[string]fs.AuthProvider{
			"testauthprovider": testAuthProvider{},
			"local":            localProvider,
		},
		adminUser: &fs.User{
			ID:       adminUserID,
			Username: "adminuser",
			Active:   true,
			Roles:    []*fs.Role{fs.RoleAdmin},
			RoleIDs:  []uuid.UUID{roleIDMap[fs.RoleAdmin.Name]},
		},
		normalUser: &fs.User{
			ID:       normalUserID,
			Username: "normaluser",
			Active:   true,
			Roles:    []*fs.Role{fs.RoleUser},
			RoleIDs:  []uuid.UUID{roleIDMap[fs.RoleUser.Name]},
		},
		inactiveUser: &fs.User{
			ID:       inactiveUserID,
			Username: "inactiveuser",
			Active:   false,
			Roles:    []*fs.Role{fs.RoleUser},
			RoleIDs:  []uuid.UUID{roleIDMap[fs.RoleUser.Name]},
		},
		seniorityUser: &fs.User{
			ID:       seniorityUserID,
			Username: "seniorityuser",
			Active:   true,
			Roles:    []*fs.Role{seniorityRole},
			RoleIDs:  []uuid.UUID{roleIDMap[seniorityRole.Name]},
		},
		notFoundUser: &fs.User{
			ID:       uuid.MustParse("00000000-0000-0000-0000-000000000099"),
			Username: "notfounduser",
			Active:   true,
			Roles:    []*fs.Role{fs.RoleUser},
			RoleIDs:  []uuid.UUID{roleIDMap[fs.RoleUser.Name]},
		},
	}

	key := testApp.Key()
	testApp.adminToken, _, _ = jwt.GenerateAccessToken(
		jwt.UserToJwtClaims(testApp.adminUser),
		key, time.Time{}, nil,
	)
	testApp.normalUserToken, _, _ = jwt.GenerateAccessToken(
		jwt.UserToJwtClaims(testApp.normalUser),
		key, time.Time{}, nil,
	)
	testApp.inactiveUserToken, _, _ = jwt.GenerateAccessToken(
		jwt.UserToJwtClaims(testApp.inactiveUser),
		key, time.Time{}, nil,
	)
	testApp.seniorityUserToken, _, _ = jwt.GenerateAccessToken(
		jwt.UserToJwtClaims(testApp.seniorityUser),
		key, time.Time{}, nil,
	)
	testApp.notFoundUserToken, _, _ = jwt.GenerateAccessToken(
		jwt.UserToJwtClaims(testApp.notFoundUser),
		key, time.Time{}, nil,
	)

	testApp.authService = as.New(testApp)
	testApp.resources = fs.NewResourcesManager()
	testApp.resources.Hooks = func() *fs.Hooks {
		return &fs.Hooks{
			PreResolve: []fs.Middleware{testApp.authService.Authorize},
		}
	}
	testApp.resources.Middlewares = append(testApp.resources.Middlewares, testApp.authService.ParseUser)

	apiGroup := testApp.resources.Group("api", &fs.Meta{Prefix: "/api"})
	apiGroup.Group("auth").
		Add(fs.Get("me", testApp.authService.Me, &fs.Meta{Public: true})).
		Group(":provider", &fs.Meta{
			Prefix: "/:provider",
			Args: fs.Args{
				"provider": {
					Required:    true,
					Type:        fs.TypeString,
					Description: "The auth provider name. Available providers: testauthprovider",
					Example:     "google",
				},
			},
		}).
		Add(
			fs.Get("login", testApp.authService.Login, &fs.Meta{Public: true}),
			fs.Get("callback", testApp.authService.Callback, &fs.Meta{Public: true}),
		)

	apiGroup.Group("content").
		Add(fs.NewResource("list", func(c fs.Context, _ any) (any, error) {
			return "blog list", nil
		}, &fs.Meta{
			Get: "/:schema",
		})).
		Add(fs.NewResource("detail", func(c fs.Context, _ any) (any, error) {
			return "blog detail", nil
		}, &fs.Meta{
			Get: "/:schema/:id",
		})).
		Add(fs.NewResource("meta", func(c fs.Context, _ any) (any, error) {
			return "blog meta", nil
		}, &fs.Meta{
			Get: "/:schema/meta",
		}))
	apiGroup.
		Group("realtime").
		Add(fs.NewResource("content", func(c fs.Context, _ any) (any, error) {
			return "realtime content", nil
		}, &fs.Meta{Get: "/content"}))

	apiGroup.
		Add(
			fs.NewResource("testuser", func(c fs.Context, _ any) (any, error) {
				return c.User(), nil
			}, &fs.Meta{Public: true}),
		).
		Add(
			fs.NewResource("test", func(c fs.Context, _ any) (any, error) {
				return "test response", nil
			}, &fs.Meta{Public: true}),
		)

	assert.NoError(t, testApp.resources.Init())
	testApp.restResolver = rr.NewRestfulResolver(&rr.ResolverConfig{
		ResourceManager: testApp.resources,
		Logger:          logger.CreateMockLogger(false),
	})

	return testApp
}

func TestCreateResource(t *testing.T) {
	testApp := createTestApp(t)
	api := fs.NewResourcesManager().Group("api")
	testApp.authService.CreateResource(api, testApp.authProviders)

	assert.NotNil(t, api.Find("api.auth.me"))
	assert.NotNil(t, api.Find("api.auth.local.login"))
	assert.NotNil(t, api.Find("api.auth.local.register"))
	assert.NotNil(t, api.Find("api.auth.local.activate"))
	assert.NotNil(t, api.Find("api.auth.local.activate/send"))
	assert.NotNil(t, api.Find("api.auth.local.recover"))
	assert.NotNil(t, api.Find("api.auth.local.recover/check"))
	assert.NotNil(t, api.Find("api.auth.local.recover/reset"))
	assert.NotNil(t, api.Find("api.auth.local.recover"))
	assert.NotNil(t, api.Find("api.auth.provider.login"))
	assert.NotNil(t, api.Find("api.auth.provider.callback"))
}

func TestGetPermissionWildcardBoundary(t *testing.T) {
	roleID := uuid.New()
	tests := []struct {
		permission, resource string
		match                bool
	}{
		{"api.content.exam.*", "api.content.exam.list", true},
		{"api.content.exam.*", "api.content.exam", true},
		{"api.content.*", "api.content.exam.list", true},
		{"api.*", "api.content.exam.list", true},
		{".*", "api.content.exam.list", true},
		{"api.content.exam.list", "api.content.exam.list", true},
		{"api.content.exam.*", "api.content.exam_answer.list", false},
		{"api.content.exam.*", "api.content.exams.list", false},
		{"api.content.exam.*", "api.content.exam-2.list", false},
		{"api.realtime.content.exam.*", "api.realtime.content.exam_answer.*", false},
		{"api.content.exam.list", "api.content.exam.listing", false},
	}
	for _, tt := range tests {
		t.Run(tt.permission+" "+tt.resource, func(t *testing.T) {
			permission := &fs.Permission{Resource: tt.permission, Value: "allow"}
			service := &as.AuthService{Roles: func() []*fs.Role {
				return []*fs.Role{{ID: roleID, Permissions: []*fs.Permission{permission}}}
			}}
			assert.Equal(t, tt.match, service.GetPermission(roleID, tt.resource) != nil)
		})
	}
}
