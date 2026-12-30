package schemaservice

import (
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
)

// checkExpressionAccess checks if the user of the request may write the setters and
// the getters of a schema. They can use the database without the permissions of a
// user, so only a root user may create, change or remove them. The current schema is
// nil if the schema is new.
func checkExpressionAccess(c fs.Context, current, updated *schema.Schema, renamed ...*db.RenameItem) error {
	if updated == nil || c.User().IsRoot() {
		return nil
	}

	for _, field := range updated.Fields {
		if field == nil {
			continue
		}

		currentField := &schema.Field{}
		if current != nil {
			if existing := findCurrentField(current, updated, field.Name, renamed); existing != nil {
				currentField = existing
			}
		}

		if field.Setter != currentField.Setter || field.Getter != currentField.Getter {
			return errors.Forbidden("Only root users can change the setter or the getter of the field %s", field.Name)
		}
	}

	return nil
}

// findCurrentField returns the field before an update, which can have another name.
// Names can also be exchanged, so a rename counts before a field with the same name.
func findCurrentField(current, updated *schema.Schema, name string, renamed []*db.RenameItem) *schema.Field {
	for _, item := range renamed {
		if item == nil || item.To != name || !current.HasField(item.From) {
			continue
		}

		// The old name must be free, or used by another renamed field.
		reused := utils.Find(renamed, func(other *db.RenameItem) bool {
			return other != nil && other.To == item.From && current.HasField(other.From)
		}) != nil
		if reused || !updated.HasField(item.From) {
			return current.Field(item.From)
		}
	}

	return current.Field(name)
}
