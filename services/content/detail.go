package contentservice

import (
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/relationaccess"
)

func (cs *ContentService) Detail(c fs.Context, _ any) (*entity.Entity, error) {
	schemaName := c.Arg("schema")
	model, err := cs.model(schemaName)
	if err != nil {
		return nil, errors.BadRequest(err.Error())
	}
	if err := cs.checkRead(c, model.Schema()); err != nil {
		return nil, err
	}

	idValue, err := parseIDArg(model.Schema(), c.Arg("id"))
	if err != nil {
		return nil, errors.NotFound(err.Error())
	}

	columns := []string{}
	if fields := c.Arg("select", ""); fields != "" {
		columns = strings.Split(fields, ",")
	}

	// Parse relation options for controlling relation field loading
	relationOptions, err := db.ParseRelationOptions(c.Arg("select_options", ""))
	if err != nil {
		return nil, errors.BadRequest(err.Error())
	}

	access := relationaccess.New(c, cs.DB().SchemaBuilder())
	if err := checkRelations(access, model.Schema(), columns, relationOptions, nil); err != nil {
		return nil, err
	}

	query := model.
		Query(db.EQ(model.Schema().PrimaryKeyName(), idValue)).
		Select(columns...)

	// Apply relation options if provided
	if relationOptions != nil {
		query = query.WithRelationOptions(relationOptions)
	}

	version, hasVersion := cs.newestVersion(c, model.Schema(), idValue)
	entity, err := query.First(c)
	if err != nil {
		return nil, queryError(err)
	}

	if err := cs.addFileLinks(model.Schema(), entity); err != nil {
		return nil, err
	}

	if schemaName == "user" {
		entity.Delete("password")
	}
	if hasVersion {
		setVersionHeader(c, version)
	}

	return entity, nil
}
