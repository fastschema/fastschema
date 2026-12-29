package schemaservice

import (
	stderrors "errors"
	"path/filepath"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
)

func (ss *SchemaService) Create(c fs.Context, newSchemaData *schema.Schema) (*schema.Schema, error) {
	if err := checkSchemaName(newSchemaData.Name); err != nil {
		return nil, err
	}

	ss.mu.Lock()
	defer ss.mu.Unlock()

	if utils.IsFileExists(ss.app.SchemaBuilder().SchemaFile(newSchemaData.Name)) {
		return nil, errors.BadRequest("schema already exists")
	}

	// add the back reference fields to the related schemas
	updateSchemas := map[string]*schema.Schema{}
	newSchemas := map[string]*schema.Schema{newSchemaData.Name: newSchemaData}
	if err := ss.addBackReferences(newSchemaData, newSchemas, updateSchemas); err != nil {
		return nil, err
	}

	if err := newSchemaData.Validate(); err != nil {
		return nil, invalidSchemaError(err)
	}
	if err := ss.checkDefaults(newSchemaData); err != nil {
		return nil, err
	}

	updateSchemas[newSchemaData.Name] = newSchemaData
	if err := ss.change(c, func(dir string) error {
		return saveSchemas(dir, updateSchemas)
	}); err != nil {
		return nil, err
	}

	return newSchemaData, nil
}

// checkDefaults refuses the defaults that new records could not be read with.
func (ss *SchemaService) checkDefaults(s *schema.Schema) error {
	client := ss.app.DB()
	if client == nil {
		return nil
	}

	return invalidDefaults(s, entdbadapter.InvalidDefaults(client.Dialect(), s))
}

func invalidDefaults(s *schema.Schema, errs []*schema.FieldError) error {
	if len(errs) == 0 {
		return nil
	}

	return errors.BadRequest("schema validation failed").
		WithData(&schema.SchemaErrors{Schema: s.Name, FieldErrors: errs})
}

func invalidSchemaError(err error) error {
	var batch *schema.SchemaErrors
	if stderrors.As(err, &batch) {
		return errors.UnprocessableEntity("schema validation failed").WithData(batch)
	}

	return errors.UnprocessableEntity(err.Error())
}

func saveSchemas(dir string, schemas map[string]*schema.Schema) error {
	for _, s := range schemas {
		if err := s.SaveToFile(filepath.Join(dir, s.Name+".json")); err != nil {
			return errors.InternalServerError("could not save schema")
		}
	}

	return nil
}
