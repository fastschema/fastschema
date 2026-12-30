// Package hiddenschema knows the system schemas that the API must treat as if they did
// not exist, also for root users, because their records have secrets, hashes of secrets or
// copies of other content. They have their own routes.
package hiddenschema

import (
	"slices"
	"strings"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
)

// tables has the table of every hidden schema.
var tables = map[string]string{
	fs.APIKeySchema:          fs.APIKeyTable,
	fs.WebhookSchema:         fs.WebhookTable,
	fs.WebhookDeliverySchema: fs.WebhookDeliveryTable,
	fs.PluginJobSchema:       fs.PluginJobTable,
	fs.AuthIssuerSchema:      fs.AuthIssuerTable,
	fs.SchemaVersionSchema:   fs.SchemaVersionTable,
	fs.BackupSchema:          fs.BackupTable,
	fs.ContentVersionSchema:  fs.ContentVersionTable,
}

// Is reports whether the schema is hidden.
func Is(name string) bool {
	_, ok := tables[name]
	return ok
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

// usedBy returns the hidden schema with this name or table, or an empty string.
func usedBy(names ...string) string {
	for hidden, table := range tables {
		for _, name := range names {
			if strings.EqualFold(name, hidden) || strings.EqualFold(name, table) {
				return hidden
			}
		}
	}

	return ""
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
			// A schema file with this name adds its fields to those of the system. It
			// belongs to an app that already had such a schema for something else.
			ownField := func(field *schema.Field) bool { return !field.IsSystemField }
			if s.Namespace != tables[s.Name] || slices.ContainsFunc(s.Fields, ownField) {
				return errors.BadRequest("The system schema '%s' cannot be changed", s.Name)
			}
		} else if IsTable(s.Namespace) {
			return errors.BadRequest("Schema '%s' cannot use the table '%s'", s.Name, s.Namespace)
		}

		for _, field := range s.Fields {
			if !field.Type.IsRelationType() || field.Relation == nil {
				continue
			}

			// The schema builder looks for a schema with the name of the junction table.
			hidden := usedBy(field.Relation.JunctionTable)
			if Is(s.Name) {
				hidden = s.Name
			} else if Is(field.Relation.TargetSchemaName) {
				hidden = field.Relation.TargetSchemaName
			}
			if hidden != "" {
				return errors.BadRequest("Relation '%s.%s' cannot use the schema '%s'", s.Name, field.Name, hidden)
			}
		}
	}

	return nil
}
