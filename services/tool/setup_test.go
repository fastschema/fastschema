package toolservice_test

import (
	"context"
	"os"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	toolservice "github.com/fastschema/fastschema/services/tool"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

func TestCreateRoleError(t *testing.T) {
	sb := &schema.Builder{}
	db := utils.Must(entdbadapter.NewTestClient(utils.Must(os.MkdirTemp("", "migrations")), sb))
	_, err := toolservice.CreateRole(context.Background(), db, &fs.Role{
		Name:        "admin",
		Description: "admin",
		Root:        true,
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), `model Role not found`)
}

func TestSetup(t *testing.T) {
	logger := logger.CreateMockLogger(true)
	// Case 1: Error when model user not found
	sb := &schema.Builder{}
	entDB := utils.Must(entdbadapter.NewTestClient(utils.Must(os.MkdirTemp("", "migrations")), sb))
	err := toolservice.Setup(
		context.Background(),
		entDB,
		logger,
		"admin",
		"admin@local.ltd",
		"123",
	)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), `model User not found`)

	sb = utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...))
	entDB = utils.Must(entdbadapter.NewTestClient(utils.Must(os.MkdirTemp("", "migrations")), sb))

	// Case 2: Success
	assert.NoError(t, toolservice.Setup(
		context.Background(),
		entDB,
		logger,
		"admin",
		"admin@local.ltd",
		"123",
	))

	roleModel := utils.Must(entDB.Model("role"))
	roleCount := utils.Must(roleModel.Query().Count(context.Background(), &db.QueryOption{
		Unique: true,
		Column: "id",
	}))

	assert.Equal(t, 3, roleCount)

	// The default roles must carry the system flag so the rename/delete guards
	// (which key off it) protect them.
	for _, name := range []string{fs.RoleAdmin.Name, fs.RoleUser.Name, fs.RoleGuest.Name} {
		role := utils.Must(roleModel.Query(db.EQ("name", name)).First(context.Background()))
		assert.Equal(t, true, role.Get("system"), "role %s must be a system role", name)
	}

	userModel := utils.Must(entDB.Model("user"))
	ctx := context.WithValue(context.Background(), "keeppassword", "true")
	adminUser := utils.Must(userModel.Query(db.EQ("username", "admin")).First(ctx))
	assert.Equal(t, "admin", adminUser.Get("username"))
	assert.Equal(t, "admin@local.ltd", adminUser.Get("email"))

	checkPassword := utils.CheckHash("123", adminUser.GetString("password"))
	assert.NoError(t, checkPassword)

	// Case 4: User already exists
	err = toolservice.Setup(
		context.Background(),
		entDB,
		logger,
		"admin",
		"admin@local.ltd",
		"123",
	)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), `user admin already exists`)
}

func TestResetAdminPasswordSuccess(t *testing.T) {
	logger := logger.CreateMockLogger(true)
	sb := utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...))
	entDB := utils.Must(entdbadapter.NewTestClient(utils.Must(os.MkdirTemp("", "migrations")), sb))

	// Setup initial admin user
	err := toolservice.Setup(
		context.Background(),
		entDB,
		logger,
		"admin",
		"admin@local.ltd",
		"123",
	)
	assert.NoError(t, err)

	// Find the admin user to get their UUID
	userModel := utils.Must(entDB.Model("user"))
	adminUser := utils.Must(userModel.Query(db.EQ("username", "admin")).First(context.Background()))
	adminID := adminUser.ID().(uuid.UUID)

	// Reset password
	err = toolservice.ResetAdminPassword(
		context.Background(),
		entDB,
		"newpassword",
		adminID,
	)
	assert.NoError(t, err)

	// Verify password change
	ctx := context.WithValue(context.Background(), "keeppassword", "true")
	adminUser = utils.Must(userModel.Query(db.EQ("id", adminID)).First(ctx))
	checkPassword := utils.CheckHash("newpassword", adminUser.GetString("password"))
	assert.NoError(t, checkPassword)
}

func TestResetAdminPasswordEmptyPassword(t *testing.T) {
	logger := logger.CreateMockLogger(true)
	sb := utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...))
	entDB := utils.Must(entdbadapter.NewTestClient(utils.Must(os.MkdirTemp("", "migrations")), sb))

	// Setup initial admin user
	err := toolservice.Setup(
		context.Background(),
		entDB,
		logger,
		"admin",
		"admin@local.ltd",
		"123",
	)
	assert.NoError(t, err)

	// Find the admin user to get their UUID
	userModel := utils.Must(entDB.Model("user"))
	adminUser := utils.Must(userModel.Query(db.EQ("username", "admin")).First(context.Background()))
	adminID := adminUser.ID().(uuid.UUID)

	// Attempt to reset password with empty password
	err = toolservice.ResetAdminPassword(
		context.Background(),
		entDB,
		"",
		adminID,
	)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "password cannot be empty")
}

func TestResetAdminPasswordUserNotFound(t *testing.T) {
	logger.CreateMockLogger(true)
	sb := utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...))
	entDB := utils.Must(entdbadapter.NewTestClient(utils.Must(os.MkdirTemp("", "migrations")), sb))

	// Attempt to reset password for non-existent user (random UUID)
	err := toolservice.ResetAdminPassword(
		context.Background(),
		entDB,
		"newpassword",
		uuid.New(),
	)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "cannot find admin user. Please setup the app first")
}

func TestResetAdminPasswordUserNotAdmin(t *testing.T) {
	logger.CreateMockLogger(true)
	sb := utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...))
	entDB := utils.Must(entdbadapter.NewTestClient(utils.Must(os.MkdirTemp("", "migrations")), sb))

	// Setup initial non-admin user
	regularUser := utils.Must(db.Create[*fs.User](context.Background(), entDB, fs.Map{
		"username": "user",
		"email":    "user@local.ltd",
		"provider": "local",
		"password": utils.Must(utils.GenerateHash("123")),
		"active":   true,
		"roles":    []*entity.Entity{},
	}))

	// Attempt to reset password for non-admin user
	err := toolservice.ResetAdminPassword(
		context.Background(),
		entDB,
		"newpassword",
		regularUser.ID,
	)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "user is not an admin")
}

func TestFindAdminID(t *testing.T) {
	ctx := context.Background()
	sb := utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...))
	client := utils.Must(entdbadapter.NewTestClient(t.TempDir(), sb))

	_, err := toolservice.FindAdminID(ctx, client, "")
	assert.ErrorContains(t, err, "Please setup the app first")

	assert.NoError(t, toolservice.Setup(ctx, client, logger.CreateMockLogger(true), "admin", "", "123"))
	admin := utils.Must(db.Builder[*fs.User](client).Where(db.EQ("username", "admin")).First(ctx))
	for _, username := range []string{"", "admin"} {
		id, err := toolservice.FindAdminID(ctx, client, username)
		assert.NoError(t, err)
		assert.Equal(t, admin.ID, id)
	}

	role := utils.Must(db.Builder[*fs.Role](client).Where(db.EQ("root", true)).First(ctx))
	utils.Must(db.Create[*fs.User](ctx, client, fs.Map{
		"username": "boss", "password": "123", "provider": "local", "roles": []*entity.Entity{entity.New(role.ID)},
	}))
	utils.Must(db.Create[*fs.User](ctx, client, fs.Map{"username": "guest", "password": "123", "provider": "local"}))

	_, err = toolservice.FindAdminID(ctx, client, "")
	assert.ErrorContains(t, err, "choose one of them: admin, boss")
	_, err = toolservice.FindAdminID(ctx, client, "guest")
	assert.ErrorContains(t, err, "not an admin")
}

func TestSetupAgain(t *testing.T) {
	ctx := context.Background()
	log := logger.CreateMockLogger(true)
	createClient := func(t *testing.T) db.Client {
		sb := utils.Must(schema.NewBuilderFromDir(t.TempDir(), fs.SystemSchemaTypes...))
		return utils.Must(entdbadapter.NewTestClient(t.TempDir(), sb))
	}

	t.Run("another admin", func(t *testing.T) {
		client := createClient(t)
		assert.NoError(t, toolservice.Setup(ctx, client, log, "admin", "admin@local.ltd", "123"))
		assert.NoError(t, toolservice.Setup(ctx, client, log, "second", "second@local.ltd", "123"))
		assert.Len(t, utils.Must(db.Builder[*fs.Role](client).Get(ctx)), 3)

		_, err := toolservice.FindAdminID(ctx, client, "second")
		assert.NoError(t, err)
	})

	t.Run("roles only", func(t *testing.T) {
		client := createClient(t)
		assert.NoError(t, toolservice.SetupRolesOnly(ctx, client, log))
		assert.NoError(t, toolservice.SetupRolesOnly(ctx, client, log))
		assert.Len(t, utils.Must(db.Builder[*fs.Role](client).Get(ctx)), 3)
	})

	t.Run("a role with the name that is not root", func(t *testing.T) {
		client := createClient(t)
		utils.Must(toolservice.CreateRole(ctx, client, &fs.Role{Name: fs.RoleAdmin.Name}))
		err := toolservice.Setup(ctx, client, log, "admin", "admin@local.ltd", "123")
		assert.ErrorContains(t, err, "is not a root role")
		assert.NotContains(t, err.Error(), "goroutine")
		assert.Len(t, utils.Must(db.Builder[*fs.Role](client).Get(ctx)), 1)
	})

	t.Run("errors have no stack trace", func(t *testing.T) {
		client := utils.Must(entdbadapter.NewTestClient(t.TempDir(), &schema.Builder{}))
		assert.NotContains(t, toolservice.Setup(ctx, client, log, "admin", "", "123").Error(), "goroutine")
		assert.NotContains(t, toolservice.SetupRolesOnly(ctx, client, log).Error(), "goroutine")
	})
}
