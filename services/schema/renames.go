package schemaservice

import (
	"context"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/hiddenschema"
)

// checkRenames refuses renames that cannot work before anything is changed. A field that is
// not part of the schema is not refused here: it can have its new name already, because the
// request is sent again, or its column can be left over from a removed field.
func checkRenames(ctx context.Context, client db.Client, data *SchemaUpdateData) error {
	for _, rename := range data.RenameFields {
		if rename == nil {
			return errors.BadRequest("an item of rename_fields is empty")
		}
	}

	inspector, _ := client.(interface {
		HasTable(ctx context.Context, name string) (bool, error)
	})
	renamed := map[string]bool{} // the new names
	for _, rename := range data.RenameTables {
		if rename == nil {
			return errors.BadRequest("an item of rename_tables is empty")
		}
		if hiddenschema.IsTable(rename.From) || hiddenschema.IsTable(rename.To) {
			return errors.BadRequest("The table '%s' cannot be renamed to '%s'", rename.From, rename.To)
		}
		if inspector == nil || renamed[rename.From] {
			continue
		}
		if exists, err := inspector.HasTable(ctx, rename.From); err != nil {
			return errors.InternalServerError().Wrap(err)
		} else if !exists {
			return errors.BadRequest("The table '%s' cannot be renamed to '%s', it does not exist", rename.From, rename.To)
		}
		renamed[rename.To] = true
	}

	return nil
}
