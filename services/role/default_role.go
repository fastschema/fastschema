package roleservice

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
)

// CheckDelete refuses to delete a default role, which the app finds by its name. The
// argument is the value of the field "system" of the role.
func CheckDelete(system bool) error {
	if system {
		return errors.BadRequest("Can't delete default roles")
	}

	return nil
}

// CheckDefaultRoles refuses an update that deletes a default role with a time of deletion,
// takes the flag "system" or the flag "root" of Admin from it, gives "root" to another one,
// or renames it. The function find returns the roles in the update that are default roles, by
// their flag "system" or by the name User or Guest. It is only called if the update can be
// refused. No role can get an empty name.
func CheckDefaultRoles(
	c context.Context,
	client db.Client,
	data *entity.Entity,
	find func() ([]*fs.Role, error),
) error {
	if err := checkNameNotEmpty(data); err != nil {
		return err
	}
	if !changesDeletionTime(data) && !takesFlag(data, "system") &&
		len(changesOf(data, "root"))+len(changesOf(data, "name")) == 0 {
		return nil
	}

	roles, err := find()
	if err != nil {
		return err
	}
	for _, role := range roles {
		if err := checkDefaultRole(c, client, role, data); err != nil {
			return err
		}
	}

	return nil
}

func checkDefaultRole(c context.Context, client db.Client, role *fs.Role, data *entity.Entity) error {
	// The app finds the roles of guests and new users by their names.
	if !role.Root && (role.System && role.Name != fs.RoleAdmin.Name || isGuestOrUser(role.Name)) && givesRoot(data) {
		return errors.BadRequest("Can't give the flag %q to the default role %s", "root", role.Name)
	}
	if !role.System {
		return nil
	}

	if changesDeletionTime(data) {
		return CheckDelete(true)
	}
	if takesFlag(data, "system") {
		return errors.BadRequest("Can't remove the flag %q from the default role %s", "system", role.Name)
	}
	if role.Root && takesFlag(data, "root") {
		admin, err := isAdmin(c, client, role)
		if err != nil {
			return err
		}
		if admin {
			return errors.BadRequest("Can't remove the flag %q from the default role %s", "root", role.Name)
		}
	}

	return checkDefaultName(c, client, role, data)
}

// checkDefaultName refuses to rename a default role. A role that was renamed before can only
// get the name of a default role that no other role has.
func checkDefaultName(c context.Context, client db.Client, role *fs.Role, data *entity.Entity) error {
	for _, change := range changesOf(data, "name") {
		name, _ := change.value.(string)
		isValue := change.block == "" || change.block == "$set"
		if isValue && name == role.Name {
			continue
		}
		if !isValue || isDefaultName(role.Name) || !isDefaultName(name) {
			return errors.BadRequest("Can't rename default roles")
		}
		if isGuestOrUser(name) && role.Root && (!takesFlag(data, "root") || givesRoot(data)) {
			return errors.BadRequest("Remove the flag %q from the role %s before it gets the name %s", "root", role.Name, name)
		}

		others, err := db.Builder[*fs.Role](client).Where(db.EQ("name", name), db.NEQ("id", role.ID)).Count(c)
		if err != nil {
			return errors.InternalServerError().Wrap(err)
		}
		if others > 0 {
			return errors.BadRequest("Another role has the name %s", name)
		}
	}

	return nil
}

// isAdmin reports whether a default role with the flag "root" is the role Admin. A role with
// another name is Admin if no default role has that name.
func isAdmin(c context.Context, client db.Client, role *fs.Role) (bool, error) {
	if isDefaultName(role.Name) {
		return role.Name == fs.RoleAdmin.Name, nil
	}

	admins, err := db.Builder[*fs.Role](client).
		Where(db.EQ("name", fs.RoleAdmin.Name), db.EQ("system", true)).
		Count(c)
	if err != nil {
		return false, errors.InternalServerError().Wrap(err)
	}

	return admins == 0, nil
}

func isGuestOrUser(name string) bool {
	return name == fs.RoleGuest.Name || name == fs.RoleUser.Name
}

func isDefaultName(name string) bool {
	return name == fs.RoleAdmin.Name || isGuestOrUser(name)
}

// fieldChange is a value for a field in an update. The block is empty for a plain value.
type fieldChange struct {
	block string
	value any
}

func changesOf(data *entity.Entity, field string) []fieldChange {
	changes := []fieldChange{}
	for _, name := range []string{"", "$set", "$add", "$clear"} {
		block, ok := data, true
		if name != "" {
			block, ok = data.Get(name).(*entity.Entity)
		}
		if !ok || block == nil {
			continue
		}
		if value, exists := block.Data().Get(field); exists {
			changes = append(changes, fieldChange{name, value})
		}
	}

	return changes
}

func changesDeletionTime(data *entity.Entity) bool {
	return slices.ContainsFunc(changesOf(data, entity.FieldDeletedAt), func(change fieldChange) bool {
		return change.value != nil || change.block == "$clear"
	})
}

// takesFlag reports whether an update sets a flag to another value than true.
func takesFlag(data *entity.Entity, flag string) bool {
	return slices.ContainsFunc(changesOf(data, flag), func(change fieldChange) bool {
		return change.block == "$add" || change.block == "$clear" || !isTrue(change.value)
	})
}

// givesRoot reports whether an update can set the flag "root" to true.
func givesRoot(data *entity.Entity) bool {
	return slices.ContainsFunc(changesOf(data, "root"), func(change fieldChange) bool {
		switch change.block {
		case "$clear":
			return false
		case "$add":
			return true
		}
		return !isFalse(change.value)
	})
}

// isFalse reports whether a value is stored as false or null, also if it is a text.
func isFalse(value any) bool {
	if value == nil || value == "" {
		return true
	}
	flag, err := strconv.ParseBool(fmt.Sprint(value))

	return err == nil && !flag
}

// isTrue reports whether a value is stored as true. SQLite would store the text "true".
func isTrue(value any) bool {
	if _, isText := value.(string); isText {
		return false
	}

	return value == true || fmt.Sprint(value) == "1"
}
