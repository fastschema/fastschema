package roleservice

import (
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
)

// Managing roles can be delegated, but only a root user may create a root role
// or change one, which includes its users.

func checkRootRole(c fs.Context, role *fs.Role) error {
	if role.Root && !c.User().IsRoot() {
		return errors.Forbidden("Only root users can change root roles")
	}

	return nil
}

func checkSetsRoot(c fs.Context, data *entity.Entity) error {
	if data == nil || c.User().IsRoot() {
		return nil
	}

	values := []any{data.Get("root")}
	for _, name := range []string{"$set", "$add"} {
		if block, ok := data.Get(name).(*entity.Entity); ok {
			values = append(values, block.Get("root"))
		}
	}

	for _, value := range values {
		if value != nil && value != false {
			return errors.Forbidden("Only root users can create root roles")
		}
	}

	return nil
}
