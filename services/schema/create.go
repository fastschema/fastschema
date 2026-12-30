package schemaservice

import (
	stderrors "errors"
	"path/filepath"

	"github.com/fastschema/fastschema/fs"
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

	if err := ss.checkWriteAccess(c, nil, newSchemaData, nil, nil); err != nil {
		return nil, err
	}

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
		var batch *schema.SchemaErrors
		if stderrors.As(err, &batch) {
			return nil, errors.UnprocessableEntity("schema validation failed").WithData(batch)
		}
		return nil, errors.UnprocessableEntity(err.Error())
	}

	updateSchemas[newSchemaData.Name] = newSchemaData
	if err := ss.change(c, func(dir string) error {
		return saveSchemas(dir, updateSchemas)
	}); err != nil {
		return nil, err
	}

	return newSchemaData, nil
}

func saveSchemas(dir string, schemas map[string]*schema.Schema) error {
	for _, s := range schemas {
		if err := s.SaveToFile(filepath.Join(dir, s.Name+".json")); err != nil {
			return errors.InternalServerError("could not save schema")
		}
	}

	return nil
}
