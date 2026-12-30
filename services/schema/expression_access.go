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
			if existing := findCurrentField(current, field.Name, renamed); existing != nil {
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
func findCurrentField(current *schema.Schema, name string, renamed []*db.RenameItem) *schema.Field {
	if field := current.Field(name); field != nil {
		return field
	}

	rename := utils.Find(renamed, func(item *db.RenameItem) bool { return item != nil && item.To == name })
	if rename == nil {
		return nil
	}

	return current.Field(rename.From)
}
