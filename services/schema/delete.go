package schemaservice

import (
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/hiddenschema"
	"github.com/fastschema/fastschema/pkg/schemastore"
)

func (ss *SchemaService) Delete(c fs.Context, _ any) (fs.Map, error) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if err := ss.finishRollback(c); err != nil {
		return nil, err
	}

	schemaName := c.Arg("name")
	currentSchema, err := ss.app.SchemaBuilder().Schema(schemaName)
	if err != nil {
		return nil, errors.NotFound(err.Error())
	}

	if hiddenschema.Is(schemaName) {
		return nil, errors.NotFound("schema %s not found", schemaName)
	}

	if currentSchema.IsSystemSchema {
		return nil, errors.BadRequest("system schema '%s' cannot be deleted", schemaName)
	}

	if err := checkDeleteAccess(c, currentSchema); err != nil {
		return nil, err
	}

	if err := ss.change(c, func(draft schemastore.Draft) error {
		for _, s := range ss.removeRelationsTo(schemaName) {
			if err := draft.Save(s); err != nil {
				return errors.InternalServerError().Wrap(err)
			}
		}

		if err := draft.Remove(schemaName); err != nil {
			return errors.InternalServerError().Wrap(err)
		}

		return nil
	}); err != nil {
		return nil, err
	}

	return fs.Map{"message": "Schema deleted"}, nil
}
