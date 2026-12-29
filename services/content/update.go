package contentservice

import (
	"bytes"
	"strings"

	"entgo.io/ent/dialect/sql/sqlgraph"
	"github.com/buger/jsonparser"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/relationaccess"
	"github.com/fastschema/fastschema/schema"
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

// checkEmptyRelations refuses an empty list as the value of a relation in an update.
// It would change nothing, while its sender expects that the related records are
// removed. The body is read again because its entity has nil for an empty list.
func checkEmptyRelations(c fs.Context, s *schema.Schema) error {
	body, err := c.Body()
	if err != nil {
		return errors.InvalidBody(err)
	}

	check := func(key, value []byte, dataType jsonparser.ValueType, _ int) error {
		field := s.Field(string(key))
		if dataType != jsonparser.Array || field == nil || !field.Type.IsRelationType() {
			return nil
		}
		if len(bytes.TrimSpace(bytes.Trim(value, "[]"))) > 0 {
			return nil
		}
		return errors.BadRequest(
			"An empty list does not change %s. Send {%q: {\"$clear\": true}} to remove all related records",
			field.Name, field.Name,
		)
	}

	return jsonparser.ObjectEach(body, func(key, value []byte, dataType jsonparser.ValueType, offset int) error {
		if string(key) == "$set" && dataType == jsonparser.Object {
			return jsonparser.ObjectEach(value, check)
		}
		return check(key, value, dataType, offset)
	})
}

func (cs *ContentService) Update(c fs.Context, _ any) (*entity.Entity, error) {
	schemaName := c.Arg("schema")
	model, err := cs.model(schemaName)
	if err != nil {
		return nil, errors.BadRequest(err.Error())
	}

	idValue, err := parseIDArg(model.Schema(), c.Arg("id"))
	if err != nil {
		return nil, errors.NotFound(err.Error())
	}

	entity, err := c.Payload()
	if err != nil {
		return nil, errors.InvalidBody(err)
	}

	if entity == nil {
		return nil, errors.BadRequest("The request has no body")
	}
	if err := checkEmptyRelations(c, model.Schema()); err != nil {
		return nil, err
	}
	if err := checkIntegers(c, model.Schema()); err != nil {
		return nil, err
	}

	request, err := cs.expectVersion(c, model.Schema(), idValue, entity)
	if err != nil {
		return nil, err
	}
	if err := cs.updateRecord(c, model, idValue, entity); err != nil {
		return nil, err
	}
	if request != nil {
		setVersionHeader(c, request.Number)
	}

	if err := entity.SetID(idValue); err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	}

	return withoutPassword(entity), nil
}

// updateRecord changes one record with the checks for the user of the request.
func (cs *ContentService) updateRecord(c fs.Context, model db.Model, id any, data *entity.Entity) error {
	pkName := model.Schema().PrimaryKeyName()
	if err := cs.checkUpdate(c, model, data, db.EQ(pkName, id)); err != nil {
		return err
	}

	data.SetIDField(pkName)
	updatedCount, err := model.Mutation().Where(db.EQ(pkName, id)).Update(c, data)
	if err != nil {
		return cs.updateError(c, model.Schema(), err)
	}

	// MySQL does not count records that already have the new values.
	if updatedCount == 0 {
		count, err := model.Query(db.EQ(pkName, id)).Count(c, nil)
		if err != nil {
			return errors.InternalServerError().Wrap(err)
		}
		if count == 0 {
			return errors.NotFound("The record does not exist")
		}
	}

	return nil
}

// withoutPassword returns the data of an update for the answer.
func withoutPassword(data *entity.Entity) *entity.Entity {
	if set, ok := data.Get("$set").(*entity.Entity); ok {
		set.Delete("password")
	}

	return data.Delete("password")
}

func (cs *ContentService) BulkUpdate(c fs.Context, _ any) (int, error) {
	model, err := cs.model(c.Arg("schema"))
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

	if err := cs.refuseBase(c, model.Schema()); err != nil {
		return 0, err
	}
	entity, err := c.Payload()
	if err != nil {
		return 0, errors.InvalidBody(err)
	}
	if entity == nil {
		return 0, errors.BadRequest("The request has no body")
	}
	if err := checkEmptyRelations(c, model.Schema()); err != nil {
		return 0, err
	}
	if err := checkIntegers(c, model.Schema()); err != nil {
		return 0, err
	}
	if entity.Empty() {
		return 0, nil
	}

	if err := cs.checkUpdate(c, model, entity, predicates...); err != nil {
		return 0, err
	}

	updatedCount, err := model.Mutation().Where(predicates...).Update(c, entity)
	if err != nil {
		return 0, cs.updateError(c, model.Schema(), err)
	}

	return updatedCount, nil
}
