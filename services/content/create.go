package contentservice

import (
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
)

func (cs *ContentService) Create(c fs.Context, _ any) (any, error) {
	schemaName := c.Arg("schema")
	model, err := cs.model(schemaName)
	if err != nil {
		return nil, errors.BadRequest(err.Error())
	}

	entity, err := c.Payload()
	if err != nil {
		return nil, errors.InvalidBody(err)
	}
	if entity == nil {
		return nil, errors.BadRequest("The request has no body")
	}
	if err := checkIntegers(c, model.Schema()); err != nil {
		return nil, err
	}
	if err := cs.checkCreate(c, model.Schema(), entity); err != nil {
		return nil, err
	}
	if pkField := model.Schema().PrimaryField(); pkField != nil {
		entity.SetIDField(pkField.Name)
	}

	if _, err := model.Create(c, entity); err != nil {
		if invalid := schema.AsValidationError(err); invalid != nil {
			return nil, invalid
		}
		if answer := cs.versionError(c, model.Schema(), err); answer != nil {
			return nil, answer
		}
		return nil, errors.BadRequest().Wrap(err)
	}

	return entity.Delete("password"), nil
}
