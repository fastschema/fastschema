package schemaservice

import (
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
)

// Managing schemas can be delegated. Setters and getters can use the database without
// the permissions of a user, and getters decide which stored values users may see. So
// only a root user may change them, or reach the columns behind them in another way.

// checkWriteAccess checks if the user of the request may create or update a schema. The
// renames are the ones that the user asks for.
func (ss *SchemaService) checkWriteAccess(
	c fs.Context,
	current, updated *schema.Schema,
	renameFields, renameTables []*db.RenameItem,
) error {
	if updated == nil || c.User().IsRoot() {
		return nil
	}

	// A new schema can also have the name of a system schema.
	if current == nil {
		current, _ = ss.app.SchemaBuilder().Schema(updated.Name)
	}
	if current == nil {
		current = &schema.Schema{}
	}

	if err := checkExpressions(current, updated); err != nil {
		return err
	}
	for _, rename := range renameFields {
		if rename != nil && hasExpression(current.Field(rename.From)) {
			return errors.Forbidden("Only root users can rename the field %s, because it has a setter or a getter", rename.From)
		}
	}
	if err := ss.checkRelationColumns(current, updated); err != nil {
		return err
	}

	return ss.checkTables(current, updated, renameTables)
}

// checkDeleteAccess checks if the user of the request may delete a schema. Its table can
// stay in the database, and a new schema could use it without the getters.
func checkDeleteAccess(c fs.Context, current *schema.Schema) error {
	if c.User().IsRoot() {
		return nil
	}

	for _, field := range current.Fields {
		if hasExpression(field) {
			return errors.Forbidden(
				"Only root users can delete the schema %s, because the field %s has a setter or a getter",
				current.Name, field.Name,
			)
		}
	}

	return nil
}

func hasExpression(field *schema.Field) bool {
	return field != nil && (field.Setter != "" || field.Getter != "")
}

// checkExpressions refuses to add, change or remove a setter or a getter, also with its
// field.
func checkExpressions(current, updated *schema.Schema) error {
	names := map[string]bool{}
	for _, field := range updated.Fields {
		if field == nil {
			continue
		}

		names[field.Name] = true
		currentField := current.Field(field.Name)
		if currentField == nil {
			currentField = &schema.Field{}
		}
		if field.Setter != currentField.Setter || field.Getter != currentField.Getter {
			return errors.Forbidden("Only root users can change the setter or the getter of the field %s", field.Name)
		}
	}

	for _, field := range current.Fields {
		if !hasExpression(field) {
			continue
		}
		if !names[field.Name] {
			return errors.Forbidden("Only root users can remove the field %s, because it has a setter or a getter", field.Name)
		}
		// Not every database distinguishes upper and lower case in the names of columns.
		for name := range names {
			if name != field.Name && strings.EqualFold(name, field.Name) {
				return errors.Forbidden("Only root users can use the name %s, because the field %s has a setter or a getter", name, field.Name)
			}
		}
	}

	return nil
}

// checkRelationColumns refuses relations that use the column of a field with a setter or
// a getter.
func (ss *SchemaService) checkRelationColumns(current, updated *schema.Schema) error {
	for _, field := range updated.Fields {
		if field == nil || field.Relation == nil {
			continue
		}

		schemas := []*schema.Schema{current, updated}
		if target, err := ss.app.SchemaBuilder().Schema(field.Relation.TargetSchemaName); err == nil {
			schemas = append(schemas, target)
		}

		for _, s := range schemas {
			for _, column := range s.Fields {
				if hasExpression(column) && (strings.EqualFold(column.Name, field.Relation.SourceColumn) ||
					strings.EqualFold(column.Name, field.Relation.TargetColumn)) {
					return errors.Forbidden("Only root users can use the column %s for a relation", column.Name)
				}
			}
		}
	}

	return nil
}

// checkTables refuses a table that belongs to something else. Its columns would be
// readable without the getters and the permissions of the other schema.
func (ss *SchemaService) checkTables(current, updated *schema.Schema, renames []*db.RenameItem) error {
	for _, rename := range renames {
		if rename != nil && (rename.From != current.Namespace || rename.To != updated.Namespace) {
			return errors.Forbidden("Only root users can rename the table %s to %s", rename.From, rename.To)
		}
	}

	if updated.Namespace == current.Namespace {
		return nil
	}

	// Not every database distinguishes upper and lower case in the names of tables.
	used := strings.EqualFold(updated.Namespace, db.ManagedObjectsTable)
	for _, s := range ss.app.SchemaBuilder().Schemas() {
		used = used || (s.Name != current.Name && strings.EqualFold(updated.Namespace, s.Namespace))
	}
	for _, relation := range ss.app.SchemaBuilder().Relations() {
		used = used || (relation.JunctionTable != "" && strings.EqualFold(updated.Namespace, relation.JunctionTable))
	}
	if used {
		return errors.Forbidden("Only root users can use the table %s, because it is already in use", updated.Namespace)
	}

	return nil
}
