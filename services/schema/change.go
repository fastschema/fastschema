package schemaservice

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/hiddenschema"
	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// A schema name is also a file name, a part of URLs and a part of resource IDs.
var validSchemaName = regexp.MustCompile(`^[\p{L}\p{N}_][\p{L}\p{N}_ -]*$`)

var conflict = errors.CreateErrorFn(http.StatusConflict)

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

// change edits the schemas and reloads the app. They are restored if the new schemas are
// invalid or the app can't be reloaded with them.
// The caller must hold ss.mu.
func (ss *SchemaService) change(c fs.Context, edit func(draft schemastore.Draft) error) (err error) {
	draft, err := ss.store().NewDraft(c, schemastore.DraftOptions{CreatedBy: userID(c)})
	if err != nil {
		return errors.From(err)
	}

	reloading := false
	defer func() {
		if err == nil {
			return
		}
		if e := draft.Rollback(c, err); e != nil {
			c.Logger().Errorf("could not restore the schema files: %s", e.Error())
			return
		}
		if reloading {
			_ = ss.reloadRestored(c)
		}
	}()

	if err = edit(draft); err != nil {
		return err
	}

	// Find mistakes before the database is changed.
	builder, err := draft.Builder(ss.app.SystemSchemas()...)
	if err != nil {
		return err
	}
	if err = ss.checkSchemas(c, ss.app.SchemaBuilder(), builder, &renamedNames{}); err != nil {
		return err
	}
	if err = CheckNames(ss.app.DB(), ss.app.SchemaBuilder(), builder, nil); err != nil {
		return err
	}

	changes := &db.Changes{}
	changes.RemovedColumns = removedColumns(ss.app.SchemaBuilder(), builder, changes)
	if err = draft.Commit(c, changes); err != nil {
		return err
	}

	reloading = true
	if err = ss.app.Reload(c, changes); err != nil {
		c.Logger().Errorf("could not reload app: %s", err.Error())
		return errors.InternalServerError().Wrap(fmt.Errorf("could not reload app: %w", err))
	}

	return nil
}

const (
	reloadTries = 3
	reloadPause = time.Second
)

// reloadRestored goes back to the schemas from before a change. If the store has to undo the
// renames, a lost connection can be a reason to fail that ends soon. The app needs its tables
// also if nobody waits for the answer anymore.
func (ss *SchemaService) reloadRestored(c fs.Context) (err error) {
	for try := 1; ; try++ {
		if err = ss.app.Reload(context.WithoutCancel(c), nil); err == nil {
			return nil
		}
		unfinished := ss.store().Unfinished()
		if unfinished == nil {
			c.Logger().Errorf("could not reload the restored schemas: %s", err.Error())
			return err
		}
		if try == reloadTries {
			c.Logger().Errorf("could not reload the restored schemas: %s. %s", err.Error(), unfinished.Error())
			return err
		}
		time.Sleep(reloadPause)
	}
}

// finishRollback completes the way back from an earlier change before a new one begins.
func (ss *SchemaService) finishRollback(c fs.Context) error {
	// A change of a table would wait for the backup, and everybody else for the change.
	if app, ok := ss.app.(interface {
		BackupRunning(ctx context.Context) bool
	}); ok && app.BackupRunning(c) {
		return conflict("A backup is running. The schemas can be changed when it has finished")
	}

	unfinished := ss.store().Unfinished()
	if unfinished == nil {
		return nil
	}
	if err := ss.app.Reload(c, nil); err != nil {
		c.Logger().Errorf("could not reload the restored schemas: %s", err.Error())
		return unfinished
	}

	return nil
}

func userID(c fs.Context) string {
	if user := c.User(); user != nil && user.ID != uuid.Nil {
		return user.ID.String()
	}

	return ""
}

// checkSchemas checks what is only known when the relations have their columns and tables.
func (ss *SchemaService) checkSchemas(c fs.Context, current, updated *schema.Builder, renames *renamedNames) error {
	if err := hiddenschema.CheckSchemas(updated); err != nil {
		return err
	}
	if err := CheckJunctionTables(current, updated); err != nil {
		return err
	}

	if err := checkGeneratedColumns(c, current, updated); err != nil {
		return err
	}

	return ss.checkFields(c, current, updated, renames)
}

// CheckJunctionTables refuses new relations that would share the junction table of
// another one, or use the table of the migrations. Relations that already do stay usable.
func CheckJunctionTables(current, updated *schema.Builder) error {
	known := map[string]bool{}
	for _, conflict := range current.JunctionTableConflicts() {
		known[conflict.Message] = true
	}

	for _, conflict := range updated.JunctionTableConflicts() {
		if !known[conflict.Message] {
			return errors.BadRequest(conflict.Message)
		}
	}

	for _, relation := range updated.Relations() {
		if strings.EqualFold(relation.JunctionTable, db.ManagedObjectsTable) && current.Relation(relation.Name) == nil {
			return errors.BadRequest(
				"Relation '%s.%s' cannot use the table '%s'", relation.SourceSchemaName, relation.SourceFieldName, relation.JunctionTable,
			)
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
		targetSchema.NewVersionKey(relation.TargetFieldName)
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
			clone.ForgetRemoved()
			changed = append(changed, clone)
		}
	}

	return changed
}
