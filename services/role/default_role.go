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
// The function hasFlag reports whether the update changes a default role that has the flag.
// It is only called for a flag that does not stay true.
func CheckFlags(data *entity.Entity, hasFlag func(flag string) (bool, error)) error {
	for _, flag := range []string{"system", "root"} {
		if !takesFlag(data, flag) {
			continue
		}
		has, err := hasFlag(flag)
		if err != nil {
			return err
		}
		if has {
			return errors.BadRequest("Can't remove the flag %q from default roles", flag)
		}
	}

	return nil
}

func checkRoleFlags(role *fs.Role, data *entity.Entity) error {
	return CheckFlags(data, func(flag string) (bool, error) {
		return role.System && (flag == "system" || role.Root), nil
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
