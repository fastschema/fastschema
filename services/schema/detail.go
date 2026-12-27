package schemaservice

import (
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/apikey"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
)

func (ss *SchemaService) Detail(c fs.Context, _ any) (*schema.Schema, error) {
	s, err := ss.app.SchemaBuilder().Schema(c.Arg("name"))
	if err != nil {
		return nil, errors.NotFound(err.Error())
	}

	if apikey.IsSchema(s.Name) {
		return nil, errors.NotFound("schema '%s' not found", s.Name)
	}

	return s.Clone(), nil
}
