// Package hiddenschema knows the system schemas that the API must treat as if they did
// not exist, also for root users, because their records have secrets or copies of other
// content. They have their own routes.
package hiddenschema

import (
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
)

// tables has the table of every hidden schema.
var tables = map[string]string{
	fs.WebhookSchema:         fs.WebhookTable,
	fs.WebhookDeliverySchema: fs.WebhookDeliveryTable,
}

// Is reports whether the schema is hidden.
func Is(name string) bool {
	_, ok := tables[name]
	return ok
}

// isName is like Is, but upper and lower case are the same.
func isName(name string) bool {
	for hidden := range tables {
		if strings.EqualFold(name, hidden) {
			return true
		}
	}

	return false
}

// IsTable reports whether the table belongs to a hidden schema. Not every database
// distinguishes upper and lower case in the names of tables.
func IsTable(name string) bool {
	for _, table := range tables {
		if strings.EqualFold(name, table) {
			return true
		}
	}

	return false
}

// WithoutArgs removes the arguments of a logged statement that uses a hidden schema.
func WithoutArgs(msg string) string {
	for _, table := range tables {
		if strings.Contains(msg, table) {
			statement, _, _ := strings.Cut(msg, " args=")
			return statement + " args=[REDACTED]"
		}
	}

	return msg
}

// CheckSchemas refuses schemas that would make the records of a hidden schema available
// as content: with a relation to it, or with the same table.
func CheckSchemas(builder *schema.Builder) error {
	for _, s := range builder.Schemas() {
		if Is(s.Name) {
			if s.Namespace != tables[s.Name] {
				return errors.BadRequest("The system schema '%s' cannot be changed", s.Name)
			}
		} else if IsTable(s.Namespace) {
			return errors.BadRequest("Schema '%s' cannot use the table '%s'", s.Name, s.Namespace)
		}

		for _, field := range s.Fields {
			if !field.Type.IsRelationType() || field.Relation == nil {
				continue
			}

			// The builder uses the schema with the name of a junction table, if there is one.
			target, junction := field.Relation.TargetSchemaName, field.Relation.JunctionTable
			if Is(s.Name) || Is(target) || isName(junction) || IsTable(junction) {
				return errors.BadRequest("Relation '%s.%s' cannot use a system schema that is not available", s.Name, field.Name)
			}
		}
	}

	return nil
}
