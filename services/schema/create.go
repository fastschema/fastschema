package schemaservice

import (
	stderrors "errors"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/fastschema/fastschema/schema"
)

func (ss *SchemaService) Create(c fs.Context, newSchemaData *schema.Schema) (*schema.Schema, error) {
	if err := checkSchemaName(newSchemaData.Name); err != nil {
		return nil, err
	}
	newSchemaData.IsJunctionSchema = false // Only the builder creates such schemas.

	ss.mu.Lock()
	defer ss.mu.Unlock()
	if err := ss.finishRollback(c); err != nil {
		return nil, err
	}

	if err := ss.checkWriteAccess(c, nil, newSchemaData, nil, nil); err != nil {
		return nil, err
	}
	if err := ss.checkVersionKeys(c, newSchemaData); err != nil {
		return nil, err
	}

	if exists, err := ss.store().Has(c, newSchemaData.Name); err != nil {
		return nil, errors.InternalServerError().Wrap(err)
	} else if exists {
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
	hasVersions, err := ss.setVersionKeys(c, newSchemaData)
	if err != nil {
		return nil, err
	}

	updateSchemas[newSchemaData.Name] = newSchemaData
	if err := ss.change(c, func(draft schemastore.Draft) error {
		return saveSchemas(draft, updateSchemas)
	}); err != nil {
		return nil, err
	}
	if hasVersions {
		warnAboutOldVersions(c, newSchemaData)
	}

	return newSchemaData, nil
}

func invalidSchemaError(err error) error {
	var batch *schema.SchemaErrors
	if stderrors.As(err, &batch) {
		return errors.UnprocessableEntity("schema validation failed").WithData(batch)
	}

	return errors.UnprocessableEntity(err.Error())
}

func saveSchemas(draft schemastore.Draft, schemas map[string]*schema.Schema) error {
	for _, s := range schemas {
		if err := draft.Save(s); err != nil {
			return errors.InternalServerError("could not save schema")
		}
	}

	return nil
}
