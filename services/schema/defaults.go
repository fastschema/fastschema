package schemaservice

import (
	"fmt"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
)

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

// WarnInvalidDefaults logs the defaults that are not accepted for a new schema. It is for
// the schemas of an existing app, which have to load at the start and by an import.
func WarnInvalidDefaults(log logger.Logger, client db.Client, schemas ...*schema.Schema) {
	if client == nil {
		return
	}
	for _, s := range schemas {
		for _, err := range entdbadapter.InvalidDefaults(client.Dialect(), s) {
			log.Warn(fmt.Sprintf("schema '%s', field '%s': %s. Correct the default in the schema", s.Name, err.Field, err.Message))
		}
	}
}
