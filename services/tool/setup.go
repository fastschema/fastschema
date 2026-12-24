package toolservice

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
)

func Setup(
	ctx context.Context,
	dbClient db.Client,
	logger logger.Logger,
	username, email, password string,
) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, string(debug.Stack()))
		}
	}()

	tx := utils.Must(dbClient.Tx(ctx))

	defer func() {
		if err != nil {
			logger.Error(err)
			if err := tx.Rollback(); err != nil {
				logger.Errorf("rollback error: %w", err)
			}
		}
	}()

	adminUser, err := db.Builder[*fs.User](tx).Where(db.EQ("username", username)).First(ctx)
	if err != nil {
		if db.IsNotFound(err) {
			err = nil
		} else {
			return err
		}
	}

	if adminUser != nil {
		return fmt.Errorf("user %s already exists", username)
	}

	adminRole, err := ensureRoles(ctx, tx)
	if err != nil {
		return err
	}

	if _, err := db.Create[*fs.User](ctx, tx, fs.Map{
		"username": username,
		"email":    email,
		"password": password,
		"provider": "local",
		"active":   true,
		"roles":    []*entity.Entity{entity.New(adminRole.ID)},
	}); err != nil {
		return fmt.Errorf("cannot create user %s: %w", username, err)
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	logger.Info("Setup root user successfully")

	return nil
}

// SetupRolesOnly seeds the built-in roles without creating a password root. It
// is used when local login is disabled: no password account can sign in, so the
// admin is bootstrapped on first federated login via the admin-email allowlist.
func SetupRolesOnly(
	ctx context.Context,
	dbClient db.Client,
	logger logger.Logger,
) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, string(debug.Stack()))
		}
	}()

	tx := utils.Must(dbClient.Tx(ctx))

	defer func() {
		if err != nil {
			logger.Error(err)
			if err := tx.Rollback(); err != nil {
				logger.Errorf("rollback error: %w", err)
			}
		}
	}()

	if _, err := ensureRoles(ctx, tx); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	logger.Info("Setup roles successfully; sign in with a configured admin email to gain admin access")

	return nil
}

// ensureRoles creates the built-in roles that do not exist, and returns the admin role.
func ensureRoles(ctx context.Context, dbc db.Client) (admin *fs.Role, err error) {
	for _, roleData := range []*fs.Role{fs.RoleAdmin, fs.RoleUser, fs.RoleGuest} {
		role, err := db.Builder[*fs.Role](dbc).Where(db.EQ("name", roleData.Name)).First(ctx)
		if db.IsNotFound(err) {
			role, err = CreateRole(ctx, dbc, roleData)
		}
		if err != nil {
			return nil, fmt.Errorf("cannot set up role %s: %w", roleData.Name, err)
		}

		if roleData == fs.RoleAdmin {
			if !role.Root {
				return nil, fmt.Errorf("role %s already exists, but it is not a root role", role.Name)
			}
			admin = role
		}
	}

	return admin, nil
}

func CreateRole(ctx context.Context, dbc db.Client, roleData *fs.Role) (*fs.Role, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("failed to generate UUIDv7 for role: %w", err)
	}
	return db.Create[*fs.Role](ctx, dbc, entity.New(id.String()).
		Set("name", roleData.Name).
		Set("description", roleData.Description).
		Set("root", roleData.Root).
		Set("system", roleData.System))
}

// FindAdminID returns the ID of the root user with the username. The username can
// be empty if there is only one root user.
func FindAdminID(ctx context.Context, dbClient db.Client, username string) (uuid.UUID, error) {
	roles, err := db.Builder[*fs.Role](dbClient).
		Where(db.EQ("root", true)).
		Select("id", "users.id", "users.username").
		Get(ctx)
	if err != nil {
		return uuid.Nil, err
	}

	admins := map[string]uuid.UUID{}
	for _, role := range roles {
		for _, user := range role.Users {
			admins[user.Username] = user.ID
		}
	}

	names := slices.Sorted(maps.Keys(admins))
	if len(names) == 0 {
		return uuid.Nil, errors.New("cannot find admin user. Please setup the app first")
	}

	if username == "" {
		if len(names) > 1 {
			return uuid.Nil, fmt.Errorf("there are several admin users, choose one of them: %s", strings.Join(names, ", "))
		}
		username = names[0]
	}

	id, ok := admins[username]
	if !ok {
		return uuid.Nil, fmt.Errorf("user '%s' is not an admin", username)
	}

	return id, nil
}

func ResetAdminPassword(ctx context.Context,
	dbClient db.Client,
	password string,
	id uuid.UUID,
) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, string(debug.Stack()))
		}
	}()

	tx := utils.Must(dbClient.Tx(ctx))

	defer func() {
		if err != nil {
			fmt.Println(err)
			if err := tx.Rollback(); err != nil {
				_ = fmt.Errorf("rollback error: %w", err)
			}
		}
	}()

	if password == "" {
		return errors.New("password cannot be empty")
	}

	admin, err := db.Builder[*fs.User](tx).
		Where(db.EQ("id", id)).
		Select("id", "roles").
		First(ctx)
	if err != nil {
		if db.IsNotFound(err) {
			err = nil
		} else {
			return err
		}
	}

	if admin == nil {
		return errors.New("cannot find admin user. Please setup the app first")
	}

	if !admin.IsRoot() {
		return errors.New("user is not an admin")
	}

	utils.Must(db.Update[*fs.User](ctx, tx, fs.Map{
		"password": password,
	}, []*db.Predicate{db.EQ("id", id)}))

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%s", err.Error())
	}

	fmt.Println("Reset admin password successfully")

	return nil
}
