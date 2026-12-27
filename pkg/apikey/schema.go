package apikey

import (
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
)

// IsSchema reports whether a schema holds the keys. The API for content and schemas
// must behave as if it did not exist, also for root users.
func IsSchema(name string) bool {
	return name == fs.APIKeySchema
}

// IsTable reports whether a table holds the keys. Not every database distinguishes
// upper and lower case in the names of tables.
func IsTable(name string) bool {
	return strings.EqualFold(name, fs.APIKeyTable)
}

// CheckSchemas refuses schemas that would make the keys available as content: with a
// relation to them, or with the same table.
func CheckSchemas(builder *schema.Builder) error {
	for _, s := range builder.Schemas() {
		if IsSchema(s.Name) {
			if s.Namespace != fs.APIKeyTable {
				return errors.BadRequest("The system schema '%s' cannot be changed", s.Name)
			}
		} else if IsTable(s.Namespace) {
			return errors.BadRequest("Schema '%s' cannot use the table '%s'", s.Name, s.Namespace)
		}

		for _, field := range s.Fields {
			if !field.Type.IsRelationType() || field.Relation == nil {
				continue
			}
			if IsSchema(s.Name) || IsSchema(field.Relation.TargetSchemaName) || IsTable(field.Relation.JunctionTable) {
				return errors.BadRequest("Relation '%s.%s' cannot use the schema '%s'", s.Name, field.Name, fs.APIKeySchema)
			}
		}
	}

	return nil
}
