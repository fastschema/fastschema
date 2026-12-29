package roleservice

import "github.com/fastschema/fastschema/pkg/errors"

// CheckDelete refuses to delete a default role, which the app finds by its name. The
// argument is the value of the field "system" of the role.
func CheckDelete(system bool) error {
	if system {
		return errors.BadRequest("Can't delete default roles")
	}

	return nil
}
