package contentservice

import (
	"strings"

	"entgo.io/ent/dialect/sql/sqlgraph"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/relationaccess"
)

// isValidationError checks if the error is a client input validation error
// that should return 400 Bad Request instead of 500 Internal Server Error
func isValidationError(err error) bool {
	if err == nil {
		return false
	}
	if sqlgraph.IsConstraintError(err) {
		return true
	}
	msg := err.Error()
	// Invalid column/field errors are client input errors
	return strings.Contains(msg, "column") && strings.Contains(msg, "not found")
}

func (cs *ContentService) Update(c fs.Context, _ any) (*entity.Entity, error) {
	schemaName := c.Arg("schema")
	model, err := cs.DB().Model(schemaName)
	if err != nil {
		return nil, errors.BadRequest(err.Error())
	}

	idValue, err := parseIDArg(model.Schema(), c.Arg("id"))
	if err != nil {
		return nil, errors.NotFound(err.Error())
	}

	pkName := model.Schema().PrimaryKeyName()
	entity, err := c.Payload()
	if err != nil {
		return nil, errors.BadRequest(err.Error())
	}

	if entity == nil {
		return nil, errors.BadRequest("The request has no body")
	}

	if err := cs.checkUpdate(c, model, entity, db.EQ(pkName, idValue)); err != nil {
		return nil, err
	}

	entity.SetIDField(pkName)
	updatedCount, err := model.Mutation().Where(db.EQ(pkName, idValue)).Update(c, entity)
	if err != nil {
		if isValidationError(err) {
			return nil, errors.BadRequest().Wrap(err)
		}
		return nil, errors.InternalServerError().Wrap(err)
	}

	// MySQL does not count records that already have the new values.
	if updatedCount == 0 {
		count, err := model.Query(db.EQ(pkName, idValue)).Count(c, nil)
		if err != nil {
			return nil, errors.InternalServerError().Wrap(err)
		}
		if count == 0 {
			return nil, errors.NotFound("The record does not exist")
		}
	}

	if err := entity.SetID(idValue); err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}

	return entity.Delete("password"), nil
}

func (cs *ContentService) BulkUpdate(c fs.Context, _ any) (int, error) {
	model, err := cs.DB().Model(c.Arg("schema"))
	if err != nil {
		return 0, errors.BadRequest(err.Error())
	}

	predicates, err := db.CreatePredicatesFromFilterObject(
		cs.DB().SchemaBuilder(),
		model.Schema(),
		c.Arg("filter"),
	)
	if err != nil {
		return 0, errors.BadRequest(err.Error())
	}

	// The number of changed records tells which ones match.
	access := relationaccess.New(c, cs.DB().SchemaBuilder())
	if err := access.Predicates(model.Schema(), predicates...); err != nil {
		return 0, err
	}

	entity, err := c.Payload()
	if err != nil {
		return 0, errors.BadRequest(err.Error())
	}
	if entity == nil {
		return 0, errors.BadRequest("The request has no body")
	}
	if entity.Empty() {
		return 0, nil
	}

	if err := cs.checkUpdate(c, model, entity, predicates...); err != nil {
		return 0, err
	}

	updatedCount, err := model.Mutation().Where(predicates...).Update(c, entity)
	if err != nil {
		if isValidationError(err) {
			return 0, errors.BadRequest().Wrap(err)
		}
		return 0, errors.InternalServerError().Wrap(err)
	}

	return updatedCount, nil
}
