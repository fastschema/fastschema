package schemaservice

import (
	"slices"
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
		if rename == nil {
			continue
		}
		if columnHasExpression(current, rename.From) {
			return errors.Forbidden("Only root users can rename the field %s, because it has a setter or a getter", rename.From)
		}
		if columnHasExpression(current, rename.To) {
			return errors.Forbidden("Only root users can rename a field to %s, because that field has a setter or a getter", rename.To)
		}
		// The column of a relation is renamed with it.
		field := current.Field(rename.From)
		if field != nil && field.Relation != nil && field.Relation.HasFKs() && columnHasExpression(current, field.Relation.SourceColumn) {
			return errors.Forbidden("Only root users can rename the field %s, because its column has a setter or a getter", rename.From)
		}
	}
	if err := ss.checkRelationColumns(current, updated); err != nil {
		return err
	}
	if err := checkVersionAccess(current, updated, renameFields); err != nil {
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

// columnHasExpression reports whether a column belongs to a field with a setter or a getter.
// Not every database distinguishes upper and lower case in the names of columns.
func columnHasExpression(s *schema.Schema, column string) bool {
	return slices.ContainsFunc(s.Fields, func(field *schema.Field) bool {
		return hasExpression(field) && strings.EqualFold(field.Name, column)
	})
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
// a getter. A client can send back the generated columns of the relations that it has read.
func (ss *SchemaService) checkRelationColumns(current, updated *schema.Schema) error {
	for _, field := range updated.Fields {
		if field == nil || field.Relation == nil || keepsColumns(current.Field(field.Name), field.Relation) {
			continue
		}

		schemas := []*schema.Schema{current, updated}
		if target, err := ss.app.SchemaBuilder().Schema(field.Relation.TargetSchemaName); err == nil {
			schemas = append(schemas, target)
		}

		for _, s := range schemas {
			for _, column := range []string{field.Relation.SourceColumn, field.Relation.TargetColumn} {
				if columnHasExpression(s, column) {
					return errors.Forbidden("Only root users can use the column %s for a relation", column)
				}
			}
		}
	}

	return nil
}

// keepsColumns reports whether the field already has a relation with these columns. Names that
// are missing stay as they are, see Relation.KeepNames.
func keepsColumns(field *schema.Field, relation *schema.Relation) bool {
	if field == nil || field.Relation == nil {
		return false
	}
	current := field.Relation

	return current.Type == relation.Type && current.Owner == relation.Owner && current.TargetSchemaName == relation.TargetSchemaName &&
		(relation.SourceColumn == "" || relation.SourceColumn == current.SourceColumn) &&
		(relation.TargetColumn == "" || relation.TargetColumn == current.TargetColumn)
}

// checkGeneratedColumns does the same as checkRelationColumns for the columns that get their
// names from the relations. Relations that already have such a column stay usable.
func checkGeneratedColumns(c fs.Context, current, updated *schema.Builder) error {
	if c.User().IsRoot() {
		return nil
	}

	for _, s := range updated.Schemas() {
		before, err := current.Schema(s.Name)
		if err != nil {
			before = &schema.Schema{}
		}
		for _, field := range s.Fields {
			if !field.Type.IsRelationType() || field.Relation == nil || !field.Relation.HasFKs() {
				continue
			}
			column := field.Relation.SourceColumn
			known := before.Field(field.Name)
			if known != nil && known.Relation != nil && known.Relation.HasFKs() && known.Relation.SourceColumn == column {
				continue
			}
			if columnHasExpression(s, column) {
				return errors.Forbidden("Only root users can use the column %s for a relation", column)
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
