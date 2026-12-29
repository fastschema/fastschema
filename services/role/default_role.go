package roleservice

import (
	"fmt"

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

// CheckFlags refuses an update that takes the flag "system" or "root" from a default role.
// "root" can be taken from the roles that do not begin with it, so that giving it to them
// can be undone. The function withFlag returns the names of the default roles in the update
// that have the flag. It is only called for a flag that does not stay true.
func CheckFlags(data *entity.Entity, withFlag func(flag string) ([]string, error)) error {
	for _, flag := range []string{"system", "root"} {
		if !takesFlag(data, flag) {
			continue
		}
		names, err := withFlag(flag)
		if err != nil {
			return err
		}
		for _, name := range names {
			if flag == "root" && (name == fs.RoleUser.Name || name == fs.RoleGuest.Name) {
				continue
			}
			return errors.BadRequest("Can't remove the flag %q from the default role %s", flag, name)
		}
	}

	return nil
}

func checkRoleFlags(role *fs.Role, data *entity.Entity) error {
	return CheckFlags(data, func(flag string) ([]string, error) {
		if role.System && (flag == "system" || role.Root) {
			return []string{role.Name}, nil
		}
		return nil, nil
	})
}

// takesFlag reports whether an update sets a flag to another value than true.
func takesFlag(data *entity.Entity, flag string) bool {
	if value, exists := data.Data().Get(flag); exists && !isTrue(value) {
		return true
	}

	for _, name := range []string{"$set", "$add", "$clear"} {
		block, ok := data.Get(name).(*entity.Entity)
		if !ok {
			continue
		}
		if value, exists := block.Data().Get(flag); exists && (name != "$set" || !isTrue(value)) {
			return true
		}
	}

	return false
}

// isTrue reports whether a value is stored as true. SQLite would store the text "true".
func isTrue(value any) bool {
	if _, isText := value.(string); isText {
		return false
	}

	return value == true || fmt.Sprint(value) == "1"
}
