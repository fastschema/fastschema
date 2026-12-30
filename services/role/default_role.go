package roleservice

import (
	"fmt"
	"slices"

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
// or that takes the flag "system" or "root" from it. "root" can be taken from the roles that
// do not begin with it, so that giving it to them can be undone. The function withFlag
// returns the names of the default roles in the update that have the flag. It is only
// called if the update can be refused. No role can get an empty name.
func CheckDefaultRoles(data *entity.Entity, withFlag func(flag string) ([]string, error)) error {
	if err := checkNameNotEmpty(data); err != nil {
		return err
	}

	if changesDeletionTime(data) {
		names, err := withFlag("system")
		if err != nil {
			return err
		}
		if err := CheckDelete(len(names) > 0); err != nil {
			return err
		}
	}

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

func checkDefaultRole(role *fs.Role, data *entity.Entity) error {
	return CheckDefaultRoles(data, func(flag string) ([]string, error) {
		if role.System && (flag == "system" || role.Root) {
			return []string{role.Name}, nil
		}
		return nil, nil
	})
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

// isTrue reports whether a value is stored as true. SQLite would store the text "true".
func isTrue(value any) bool {
	if _, isText := value.(string); isText {
		return false
	}

	return value == true || fmt.Sprint(value) == "1"
}
