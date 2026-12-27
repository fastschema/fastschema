package schemaservice

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/hiddenschema"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// A schema name is also a file name, a part of URLs and a part of resource IDs.
var validSchemaName = regexp.MustCompile(`^[\p{L}\p{N}_][\p{L}\p{N}_ -]*$`)

func checkSchemaName(name string) error {
	// A system schema has a file as soon as it is changed, but these must not have one.
	if hiddenschema.Is(name) {
		return errors.BadRequest("schema already exists")
	}

	if !validSchemaName.MatchString(name) {
		return errors.UnprocessableEntity(
			"invalid schema name '%s': use letters, numbers, spaces, hyphens and underscores", name,
		)
	}

	return nil
}

// change edits the schema files and reloads the app. The files are restored if
// the new schemas are invalid or the app can't be reloaded with them.
// The caller must hold ss.mu.
func (ss *SchemaService) change(c fs.Context, edit func(dir string) error) (err error) {
	dir := ss.app.SchemaBuilder().Dir()
	backup, err := readSchemaFiles(dir)
	if err != nil {
		return errors.InternalServerError().Wrap(err)
	}

	reloading := false
	defer func() {
		if err == nil {
			return
		}
		if e := restoreSchemaFiles(dir, backup); e != nil {
			c.Logger().Errorf("could not restore the schema files: %s", e.Error())
			return
		}
		if reloading {
			if e := ss.app.Reload(c, nil); e != nil {
				c.Logger().Errorf("could not reload the restored schemas: %s", e.Error())
			}
		}
	}()

	if err = edit(dir); err != nil {
		return err
	}

	// Find mistakes before the database is changed.
	builder, err := schema.NewBuilderFromDir(dir, ss.app.SystemSchemas()...)
	if err != nil {
		return err
	}
	if err = hiddenschema.CheckSchemas(builder); err != nil {
		return err
	}
	if err = checkJunctionTables(ss.app.SchemaBuilder(), builder); err != nil {
		return err
	}

	reloading = true
	if err = ss.app.Reload(c, nil); err != nil {
		c.Logger().Errorf("could not reload app: %s", err.Error())
		return errors.InternalServerError().Wrap(fmt.Errorf("could not reload app: %w", err))
	}

	return nil
}

// checkJunctionTables refuses new relations that would share the junction table of
// another one. Relations that already do stay usable.
func checkJunctionTables(current, updated *schema.Builder) error {
	known := map[string]bool{}
	for _, conflict := range current.JunctionTableConflicts() {
		known[conflict.Message] = true
	}

	for _, conflict := range updated.JunctionTableConflicts() {
		if !known[conflict.Message] {
			return errors.BadRequest(conflict.Message)
		}
	}

	return nil
}

func readSchemaFiles(dir string) (map[string][]byte, error) {
	names, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}

	files := make(map[string][]byte, len(names))
	for _, name := range names {
		if files[name], err = os.ReadFile(name); err != nil {
			return nil, err
		}
	}

	return files, nil
}

func restoreSchemaFiles(dir string, files map[string][]byte) error {
	names, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return err
	}

	for _, name := range names {
		if _, ok := files[name]; !ok {
			if err := os.Remove(name); err != nil {
				return err
			}
		}
	}

	for name, data := range files {
		if err := os.WriteFile(name, data, 0600); err != nil {
			return err
		}
	}

	return nil
}

// addBackReferences adds the fields that the relations of a new schema need to
// the existing target schemas. Changed schemas are clones and stored in changed.
func (ss *SchemaService) addBackReferences(
	newSchema *schema.Schema,
	newSchemas map[string]*schema.Schema,
	changed map[string]*schema.Schema,
) error {
	for _, field := range newSchema.Fields {
		if !field.Type.IsRelationType() {
			continue
		}

		if err := field.Init(newSchema.Name); err != nil {
			return errors.InternalServerError("could not initialize field")
		}

		// The new schemas have to define their own fields.
		relation := field.Relation
		if relation == nil {
			continue // Reported by the validation.
		}
		if _, isNew := newSchemas[relation.TargetSchemaName]; isNew {
			continue
		}

		targetSchema, ok := changed[relation.TargetSchemaName]
		if !ok {
			current, err := ss.app.SchemaBuilder().Schema(relation.TargetSchemaName)
			if err != nil {
				return errors.BadRequest(
					"Invalid field '%s.%s'. Target schema '%s' not found",
					newSchema.Name,
					field.Name,
					relation.TargetSchemaName,
				)
			}
			targetSchema = current.Clone()
		}

		if targetSchema.HasField(relation.TargetFieldName) {
			return errors.BadRequest(
				"Invalid field '%s.%s'. Target schema '%s' already has field '%s'",
				newSchema.Name,
				field.Name,
				relation.TargetSchemaName,
				relation.TargetFieldName,
			)
		}

		isTargetRelationOwner := !relation.Owner
		targetSchema.Fields = append(targetSchema.Fields, &schema.Field{
			Type:     schema.TypeRelation,
			Name:     relation.TargetFieldName,
			Label:    cases.Title(language.Und, cases.NoLower).String(relation.TargetFieldName),
			Optional: isTargetRelationOwner,
			Sortable: false,
			Relation: backReference(relation, newSchema.Name, field.Name, isTargetRelationOwner),
		})
		changed[targetSchema.Name] = targetSchema
	}

	return nil
}

// backReference returns the relation of the other side.
func backReference(relation *schema.Relation, schemaName, fieldName string, optional bool) *schema.Relation {
	backRef := &schema.Relation{
		TargetSchemaName: schemaName,
		TargetFieldName:  fieldName,
		Type:             relation.Type,
		Owner:            !relation.Owner,
		Optional:         optional,
	}

	// Both sides use the same junction table.
	if relation.Type.IsM2M() {
		backRef.JunctionTable = relation.JunctionTable
		backRef.SourceColumn = relation.TargetColumn
		backRef.TargetColumn = relation.SourceColumn
	}

	return backRef
}

// removeRelationsTo returns copies of the other schemas that have relations to a
// schema, without these relations.
func (ss *SchemaService) removeRelationsTo(name string) []*schema.Schema {
	var changed []*schema.Schema
	for _, s := range ss.app.SchemaBuilder().Schemas() {
		if s.Name == name || s.IsJunctionSchema {
			continue
		}

		clone := s.Clone()
		clone.Fields = utils.Filter(clone.Fields, func(field *schema.Field) bool {
			return !field.Type.IsRelationType() || field.Relation.TargetSchemaName != name
		})
		if len(clone.Fields) != len(s.Fields) {
			changed = append(changed, clone)
		}
	}

	return changed
}
