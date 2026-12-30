package schemaservice

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/hiddenschema"
	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

type SchemaUpdateData struct {
	Data         *schema.Schema   `json:"schema"`
	RenameFields []*db.RenameItem `json:"rename_fields"`
	RenameTables []*db.RenameItem `json:"rename_tables"`
}

type SchemaUpdate struct {
	currentSchemaBuilder *schema.Builder           // the current schema builder
	currentSchema        *schema.Schema            // the current schema to be updated. Get from the current schema builder
	updateData           *SchemaUpdateData         // data from request, including the new schema data and rename fields
	draft                schemastore.Draft         // the new schemas, nil until they are copied from the current ones
	newSchemaBuilder     *schema.Builder           // the new schema builder with the schemas of the draft
	updateSchemas        map[string]*schema.Schema // schemas that need to be updated, includes: current schema, related schemas
	systemSchemas        []any                     // inherited system schemas, like User, Role, etc.
	removedJunctions     []string                  // the junction tables that no relation uses anymore
	hasOldVersions       bool                      // versions are turned on, and there are some from before
	repeatedRenames      []*db.RenameItem          // the other sides of renames that are done already
}

func (ss *SchemaService) Update(
	c fs.Context,
	updateData *SchemaUpdateData,
) (_ *schema.Schema, err error) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if err := ss.finishRollback(c); err != nil {
		return nil, err
	}

	su := &SchemaUpdate{
		updateData:           updateData,
		currentSchemaBuilder: ss.app.SchemaBuilder(),
		updateSchemas:        map[string]*schema.Schema{},
		systemSchemas:        ss.app.SystemSchemas(),
	}

	if su.currentSchema, err = su.currentSchemaBuilder.Schema(c.Arg("name")); err != nil {
		return nil, errors.NotFound(err.Error())
	}

	if hiddenschema.Is(su.currentSchema.Name) {
		return nil, errors.NotFound("schema %s not found", su.currentSchema.Name)
	}

	if su.updateData.Data == nil {
		return nil, errors.BadRequest("schema update data is required")
	}
	// The flags of the system should not be changed from the frontend.
	su.updateData.Data.IsJunctionSchema = su.currentSchema.IsJunctionSchema
	for _, field := range su.updateData.Data.Fields {
		if field != nil && su.currentSchema.HasField(field.Name) {
			field.KeepDeclaration(su.currentSchema.Field(field.Name))
		}
	}
	if err := su.updateData.Data.ValidateRules(); err != nil {
		return nil, invalidSchemaError(err)
	}
	if err := su.checkDefaults(ss.app.DB()); err != nil {
		return nil, err
	}

	if su.updateData.Data.Name != su.currentSchema.Name {
		if err := checkSchemaName(su.updateData.Data.Name); err != nil {
			return nil, err
		}
		if su.currentSchema.IsSystemSchema {
			return nil, errors.BadRequest("system schema '%s' cannot be renamed", su.currentSchema.Name)
		}
		if _, err := su.currentSchemaBuilder.Schema(su.updateData.Data.Name); err == nil {
			return nil, errors.BadRequest("schema '%s' already exists", su.updateData.Data.Name)
		}
	}

	if err := ss.checkWriteAccess(
		c, su.currentSchema, updateData.Data, updateData.RenameFields, updateData.RenameTables,
	); err != nil {
		return nil, err
	}
	if err := checkRenames(c, ss.app.DB(), su.updateData); err != nil {
		return nil, err
	}
	if su.hasOldVersions, err = ss.hasOldVersions(c, su.updateData.Data, su.currentSchema); err != nil {
		return nil, err
	}

	if su.draft, err = ss.store().NewDraft(c, schemastore.DraftOptions{Backup: true, CreatedBy: userID(c)}); err != nil {
		return nil, errors.From(err)
	}

	if err = su.update(c, ss); err != nil {
		su.discard(c, err)
		return nil, err
	}
	if err = CheckNames(ss.app.DB(), su.currentSchemaBuilder, su.newSchemaBuilder, su.updateData.RenameTables); err != nil {
		su.discard(c, err)
		return nil, err
	}

	changes := &db.Changes{
		RenameTables: su.updateData.RenameTables,
		RenameFields: su.updateData.RenameFields,

		RemovedJunctions: su.removedJunctions,
	}
	changes.RemovedColumns = removedColumns(su.currentSchemaBuilder, su.newSchemaBuilder, changes)
	if err = su.draft.Commit(c, changes); err != nil {
		su.discard(c, err)
		return nil, err
	}

	if err = ss.app.Reload(c, changes); err != nil {
		if e := su.draft.Rollback(c, err); e != nil {
			return nil, errors.InternalServerError().Wrap(e)
		}

		if e := ss.reloadRestored(c); e != nil {
			return nil, errors.InternalServerError().Wrap(e)
		}

		return nil, errors.InternalServerError().Wrap(err)
	}
	if su.hasOldVersions {
		warnAboutOldVersions(c, updateData.Data)
	}

	return ss.app.SchemaBuilder().Schema(updateData.Data.Name)
}

// discard removes the draft of an update that has not changed the current schemas.
func (su *SchemaUpdate) discard(c fs.Context, cause error) {
	if err := su.draft.Rollback(c, cause); err != nil {
		c.Logger().Errorf("could not remove the draft of the schemas: %s", err.Error())
	}
}

// checkDefaults refuses the new and the changed defaults that new records could not be read
// with. One that the schema already has does not prevent other changes.
func (su *SchemaUpdate) checkDefaults(client db.Client) error {
	if client == nil {
		return nil
	}

	updated := su.updateData.Data
	names := map[string]string{}
	for _, rename := range su.updateData.RenameFields {
		if rename != nil {
			names[rename.To] = rename.From
		}
	}
	errs := utils.Filter(entdbadapter.InvalidDefaults(client.Dialect(), updated), func(err *schema.FieldError) bool {
		name := err.Field
		if from, ok := names[name]; ok {
			name = from
		}
		field, current := updated.Field(err.Field), su.currentSchema.Field(name)
		return current == nil || current.Type != field.Type || !reflect.DeepEqual(current.Default, field.Default)
	})

	return invalidDefaults(updated, errs)
}

func (su *SchemaUpdate) update(c fs.Context, ss *SchemaService) (err error) {
	// add the type and schema information to the rename fields
	su.updateData.RenameFields = utils.Map(su.updateData.RenameFields, func(rf *db.RenameItem) *db.RenameItem {
		rf.Type = "column"
		rf.SchemaName = su.currentSchema.Name
		rf.SchemaNamespace = su.currentSchema.Namespace
		return rf
	})

	su.completeRepeatedRenames()
	if err := su.updateBasicData(); err != nil {
		return err
	}
	exclude := su.updateData.Data.Versions.Clone()

	if err := su.updateRelatedSchemasBackRefs(); err != nil {
		return err
	}

	renames := su.renamedNames()
	su.updateExcludedFields(exclude, renames)
	su.keepVersionKeys(renames)

	for _, s := range su.updateSchemas {
		if err = su.draft.Save(s); err != nil {
			return err
		}
	}

	su.newSchemaBuilder, err = su.draft.Builder(su.systemSchemas...)
	if err != nil {
		return err
	}

	if err := ss.checkSchemas(c, su.currentSchemaBuilder, su.newSchemaBuilder, renames); err != nil {
		return err
	}

	su.removedJunctions = su.findRemovedJunctions()

	// Check rename relation fields
	for _, f := range su.updateData.Data.Fields {
		// if field exist in su.currentSchema,
		// then the current relation field is not a new relation field, no need to check for field rename.
		// otherwise, add the back reference field
		if !f.Type.IsRelationType() || su.currentSchema.HasField(f.Name) {
			continue
		}

		if err := su.applyRenameRelationField(f); err != nil {
			return err
		}
	}

	su.updateData.RenameFields = utils.Filter(su.updateData.RenameFields, func(rf *db.RenameItem) bool {
		return rf.From != rf.To && !su.isRepeated(rf)
	})

	return nil
}

// isRepeated reports whether a relation has its new name already, because the request is sent
// again after a success.
func (su *SchemaUpdate) isRepeated(rename *db.RenameItem) bool {
	current, updated := su.currentSchema.Field(rename.To), su.updateData.Data.Field(rename.To)
	return rename.SchemaName == su.currentSchema.Name && !su.currentSchema.HasField(rename.From) &&
		current != nil && current.Relation != nil && updated != nil && updated.Relation != nil
}

// completeRepeatedRenames prepares the schema of a request that is sent again.
func (su *SchemaUpdate) completeRepeatedRenames() {
	data := su.updateData.Data
	for _, rename := range su.updateData.RenameFields {
		if !su.isRepeated(rename) || data.HasField(rename.From) {
			continue
		}
		// A client can send the generated column with its former name. It is not a new field.
		data.Fields = utils.Filter(data.Fields, func(field *schema.Field) bool {
			return !field.IsGenerated() || su.currentSchema.HasField(field.Name)
		})

		// For a relation of the schema with itself, the first request can have the other side with
		// its former name or not at all, and the new one was made from the relation. Without it, the
		// same request would remove the relation now.
		relation := su.currentSchema.Field(rename.To).Relation
		otherSide := su.currentSchema.Field(relation.TargetFieldName)
		if !relation.IsSameType() || otherSide == nil || data.Field(rename.To).Relation.TargetFieldName != otherSide.Name {
			continue
		}
		data.Fields = utils.Filter(data.Fields, func(field *schema.Field) bool {
			isFormer := field.Type.IsRelationType() && field.Relation != nil &&
				field.Relation.TargetSchemaName == su.currentSchema.Name && field.Relation.TargetFieldName == rename.From
			if isFormer {
				su.repeatedRenames = append(su.repeatedRenames, &db.RenameItem{From: field.Name, To: otherSide.Name})
			}
			return !isFormer
		})
		if !data.HasField(otherSide.Name) {
			data.Fields = append(data.Fields, otherSide.Clone())
		}
	}
}

// findRemovedJunctions returns the junction tables of the many-to-many relations
// that are removed.
func (su *SchemaUpdate) findRemovedJunctions() []string {
	// Not every database distinguishes upper and lower case in the names of tables. In an app
	// that has a junction table with the name or the table of a schema, it has the content of
	// that schema.
	used := map[string]bool{}
	for _, s := range su.newSchemaBuilder.Schemas() {
		if !s.IsJunctionSchema {
			used[strings.ToLower(s.Namespace)] = true
		}
	}
	for _, relation := range su.newSchemaBuilder.Relations() {
		if relation.JunctionSchema != nil {
			used[strings.ToLower(relation.JunctionSchema.Namespace)] = true
		}
	}

	// Both sides of a relation of the schema with itself have the same table.
	for _, rename := range su.updateData.RenameFields {
		if f := su.currentSchema.Field(rename.From); f != nil && f.Type.IsRelationType() && f.Relation.JunctionSchema != nil &&
			su.updateData.Data.HasField(rename.To) {
			used[strings.ToLower(f.Relation.JunctionSchema.Namespace)] = true
		}
	}

	removed := []string{}
	for _, f := range su.currentSchema.Fields {
		if !f.Type.IsRelationType() || f.Relation.JunctionSchema == nil || su.updateData.Data.HasField(f.Name) {
			continue
		}

		junction := f.Relation.JunctionSchema
		if table := junction.Namespace; junction.IsJunctionSchema && !used[strings.ToLower(table)] {
			removed = append(removed, table)
		}
	}

	return utils.Unique(removed)
}

// if the target schema is not existed in updateSchemas, add it.
func (su *SchemaUpdate) setUpdateRelationSchema(relation *schema.Relation) error {
	if _, ok := su.updateSchemas[relation.TargetSchemaName]; !ok {
		targetSchema, err := su.currentSchemaBuilder.Schema(relation.TargetSchemaName)
		if err != nil {
			return errors.BadRequest("relation target schema '%s' not found", relation.TargetSchemaName)
		}

		su.updateSchemas[relation.TargetSchemaName] = targetSchema.Clone() // clone the schema to avoid changing the original schema
	}

	return nil
}

// Add the back reference fields to the relation target schemas.
func (su *SchemaUpdate) applyAddNewRelationFields() error {
	// loop through all the fields in the new schema data
	// and check if the relation field is added
	for _, f := range su.updateData.Data.Fields {
		// if field exist in su.currentSchema,
		// then the current relation field is not a new relation field, no need to add the back reference field.
		// otherwise, add the back reference field
		if !f.Type.IsRelationType() || su.currentSchema.HasField(f.Name) {
			continue
		}

		// new relation field may be a file field
		// need to init the field so the relation will be initialized
		if err := f.Init(su.updateData.Data.Name); err != nil {
			return errors.InternalServerError("could not initialize field")
		}
		if err := su.setUpdateRelationSchema(f.Relation); err != nil {
			return err
		}

		// check if target schema already has the back reference field
		if su.updateSchemas[f.Relation.TargetSchemaName].HasField(f.Relation.TargetFieldName) {
			return errors.BadRequest(fmt.Sprintf(
				"Invalid field '%s.%s'. Target relation field '%s' already exist in schema '%s'",
				su.currentSchema.Name,
				f.Name,
				f.Relation.TargetFieldName,
				su.updateSchemas[f.Relation.TargetSchemaName].Name,
			))
		}

		// add the back reference field to the related schema in the new schema builder
		// if the f.Relation.Owner == false, then the back reference field will be the owner and be optional
		// otherwise, the back reference will be optional if the f.Relation.Optional == true
		backRefOptional := f.Relation.Optional
		if !f.Relation.Owner {
			backRefOptional = true
		}

		backRef := backReference(f.Relation, su.currentSchema.Name, f.Name, backRefOptional)
		if former := su.formerOtherSide(f); former != nil {
			if err := backRef.KeepNames(former.Relation); err != nil {
				return errors.BadRequest(err.Error())
			}
		}

		su.updateSchemas[f.Relation.TargetSchemaName].Fields = append(
			su.updateSchemas[f.Relation.TargetSchemaName].Fields,
			&schema.Field{
				Type:     schema.TypeRelation,
				Name:     f.Relation.TargetFieldName,
				Label:    cases.Title(language.Und, cases.NoLower).String(f.Relation.TargetFieldName),
				Optional: backRefOptional,
				Sortable: false,
				Relation: backRef,
			},
		)
	}

	return nil
}

// formerOtherSide returns the current field at the other side of a relation that gets another
// name, or nil if the relation is a new one or has another target now.
func (su *SchemaUpdate) formerOtherSide(field *schema.Field) *schema.Field {
	rename := su.renameTo(field.Name)
	if rename == nil {
		return nil
	}
	former := su.currentSchema.Field(rename.From)
	if former == nil || former.Relation == nil {
		return nil
	}
	target := former.Relation.TargetSchemaName
	if target != field.Relation.TargetSchemaName &&
		(target != su.currentSchema.Name || field.Relation.TargetSchemaName != su.updateData.Data.Name) {
		return nil
	}
	targetSchema, err := su.currentSchemaBuilder.Schema(target)
	if err != nil {
		return nil
	}

	return targetSchema.Field(former.Relation.TargetFieldName)
}

// renameTo returns the rename that gives a field of the schema this name.
func (su *SchemaUpdate) renameTo(name string) *db.RenameItem {
	return utils.Find(su.updateData.RenameFields, func(rename *db.RenameItem) bool {
		return rename.SchemaName == su.currentSchema.Name && rename.To == name
	})
}

// addColumnRename adds a rename. A relation of a schema with itself can ask for it twice.
func (su *SchemaUpdate) addColumnRename(from, to string, s *schema.Schema) {
	rename := db.RenameItem{Type: "column", From: from, To: to, SchemaName: s.Name, SchemaNamespace: s.Namespace}
	if !slices.ContainsFunc(su.updateData.RenameFields, func(other *db.RenameItem) bool { return *other == rename }) {
		su.updateData.RenameFields = append(su.updateData.RenameFields, &rename)
	}
}

func (su *SchemaUpdate) applyRenameRelationField(newField *schema.Field) (err error) {
	// if the field is not renamed, then we don't need to rename the foreign key column
	rename := su.renameTo(newField.Name)
	if rename == nil {
		return nil
	}

	originalField := su.currentSchema.Field(rename.From)
	if originalField == nil {
		return schema.ErrFieldNotFound(su.currentSchema.Name, rename.From)
	}

	defer func() {
		// RenameFields will be used to rename the db table columns,
		// remove the current relation field from the RenameFields because these fields are not exist in table,
		// we use the FK columns instead of these fields.
		su.updateData.RenameFields = utils.Filter(su.updateData.RenameFields, func(rf *db.RenameItem) bool {
			// with m2m relations, we have added a rename for two columns of the junction table,
			// the two columns of the junction table have the same name with the two fields of the two relation schemas.
			// so there will be two rename fields with the same From and To:
			// - 1st: The rename that was sent from the client,
			// 				this is the renaming for the relation field of the current editting schema,
			// 				this rename will have the SchemaName equal to the original schema name and must be removed.
			// - 2nd: The rename that was added for the junction table columns,
			// 				this rename will have the SchemaName equal to the junction table name and must be kept.
			// we have to remove the 1st rename because the relation field is not exist in the current editting schema table,
			isFiltered := (rf.SchemaName == su.currentSchema.Name && // check the 1st rename
				rf.From == originalField.Name && rf.To == newField.Name) // check From and To
			return !isFiltered
		})
	}()

	relationSchema, err := su.newSchemaBuilder.Schema(newField.Relation.TargetSchemaName)
	if err != nil {
		return err
	}

	newFieldRelation := newField.Relation.Clone()
	newFieldRelation.Init(su.currentSchema, relationSchema, newField)
	originalFieldRelation := originalField.Relation

	// process the m2m relation
	if newFieldRelation.Type == schema.M2M {
		originalJunctionSchema := originalFieldRelation.JunctionSchema
		newJunctionSchema, _, err := su.newSchemaBuilder.CreateM2mJunctionSchema(su.currentSchema, newFieldRelation)
		if err != nil {
			return err
		}

		// Ent do not perform the rename table operation, so we have to do it manually.
		// - Rename the junction table columns: Add the rename columns to the RenameFields so DiffHook can rename the columns.
		// - Rename the junction table: Add the rename table to the RenameTables and manually rename the table in ApplyHook.
		if !slices.ContainsFunc(su.updateData.RenameTables, func(other *db.RenameItem) bool {
			return other.IsJunctionTable && other.From == originalJunctionSchema.Namespace
		}) {
			su.updateData.RenameTables = append(su.updateData.RenameTables, &db.RenameItem{
				Type:            "table",
				From:            originalJunctionSchema.Namespace,
				To:              newJunctionSchema.Namespace,
				IsJunctionTable: true,
			})
		}
		su.addColumnRename(originalFieldRelation.TargetColumn, newFieldRelation.TargetColumn, originalJunctionSchema)
		su.addColumnRename(originalFieldRelation.SourceColumn, newFieldRelation.SourceColumn, originalJunctionSchema)

		return nil
	}

	// Other relation types have one column, at this side or at the other one.
	if originalFieldRelation.HasFKs() && newFieldRelation.HasFKs() {
		su.addColumnRename(originalFieldRelation.SourceColumn, newFieldRelation.SourceColumn, su.currentSchema)
	}
	former, updated := su.formerOtherSide(newField), relationSchema.Field(newField.Relation.TargetFieldName)
	if former != nil && former.Relation != nil && former.Relation.HasFKs() &&
		updated != nil && updated.Relation != nil && updated.Relation.HasFKs() {
		target, err := su.currentSchemaBuilder.Schema(originalFieldRelation.TargetSchemaName)
		if err != nil {
			return err
		}
		su.addColumnRename(former.Relation.SourceColumn, updated.Relation.SourceColumn, target)
	}

	return nil
}

// Remove the back reference field from the relation target schema.
func (su *SchemaUpdate) applyRemoveRelationFields() error {
	// loop through all the fields in the current schema
	// and check if the relation field is removed
	for _, f := range su.currentSchema.Fields {
		// if relation field exist in su.updateData.Data,
		// then the current relation field is not removed, no need to remove the back reference field.
		// otherwise, remove the back reference field
		if !f.Type.IsRelationType() || su.updateData.Data.HasField(f.Name) {
			continue
		}

		if err := su.setUpdateRelationSchema(f.Relation); err != nil {
			return err
		}

		// remove the back reference field from the relation target schema
		su.updateSchemas[f.Relation.TargetSchemaName].Fields = utils.Filter(
			su.updateSchemas[f.Relation.TargetSchemaName].Fields,
			func(targetField *schema.Field) bool {
				return targetField.Name != f.Relation.TargetFieldName
			},
		)
		su.updateSchemas[f.Relation.TargetSchemaName].ForgetRemoved()
	}

	return nil
}

// When updating relation fields, there are two cases:
//   - Add new relation fields: need to add the back reference fields to the relation target schemas.
//   - Remove relation fields: need to remove the back reference fields from the relation target schemas.
func (su *SchemaUpdate) updateRelatedSchemasBackRefs() (err error) {
	if err := su.applyRemoveRelationFields(); err != nil {
		return err
	}

	if err := su.applyAddNewRelationFields(); err != nil {
		return err
	}

	return nil
}

// updateBasicData update the data that only exist in the schema json files.
func (su *SchemaUpdate) updateBasicData() (err error) {
	for _, updateField := range su.updateData.Data.Fields {
		if cf := su.currentSchema.Field(updateField.Name); cf != nil {
			// The schema file will not have the system fields, so new rules would be lost.
			if updateField.IsSystemField && updateField.Validation != nil && !updateField.SameRules(cf) {
				return errors.BadRequest(
					"the validation rules of the system field '%s' cannot be changed with the API, set them in the schema file",
					cf.Name,
				)
			}
			if err := updateField.Relation.KeepNames(cf.Relation); err != nil {
				return errors.BadRequest(err.Error())
			}
		} else if renamed := utils.Find(su.updateData.RenameFields, func(f *db.RenameItem) bool {
			return f.To == updateField.Name
		}); renamed != nil {
			if cf := su.currentSchema.Field(renamed.From); cf != nil {
				if err := updateField.Relation.KeepNames(cf.Relation); err != nil {
					return errors.BadRequest(err.Error())
				}
			}
		}
	}

	// overwrite the current schema with the new schema
	su.updateSchemas[su.updateData.Data.Name] = su.updateData.Data

	su.applyRenameSchemaNamespace()

	if err = su.applyRenameSchema(); err != nil {
		return err
	}

	return nil
}

// applyRenameSchema check if the schema name is renamed,
// if so, rename the schema name in the relation fields.
func (su *SchemaUpdate) applyRenameSchema() (err error) {
	newSchemaName := ""
	if su.currentSchema.Name != su.updateData.Data.Name {
		newSchemaName = su.updateData.Data.Name

		// if the name is changed:
		// 	- remove the current schema from the update schemas
		//	- remove the current schema from the draft
		delete(su.updateSchemas, su.currentSchema.Name)
		if err = su.draft.Remove(su.currentSchema.Name); err != nil {
			return err
		}
	}

	if newSchemaName == "" {
		return nil
	}

	// loop the current schema fields to rename the bidi relation fields
	for i, f := range su.updateData.Data.Fields {
		if !f.Type.IsRelationType() {
			continue
		}

		// if TargetSchemaName is the current schema name, then it is bidi relation
		// rename the TargetSchemaName to the new schema name
		if f.Relation.TargetSchemaName == su.currentSchema.Name {
			su.updateData.Data.Fields[i].Relation.TargetSchemaName = newSchemaName
		}
	}

	// loop through all the schemas and check:
	// if schema contains fields that have relation to the current schema,
	// then rename the relation target schema name to the new schema name
	// skip checking current schema
	for _, s := range su.currentSchemaBuilder.Schemas() {
		if s.Name == su.currentSchema.Name {
			continue
		}

		for i, field := range s.Fields {
			if !field.Type.IsRelationType() {
				continue
			}

			// check if the relation target schema should be renamed
			if field.Relation.TargetSchemaName == su.currentSchema.Name {
				// if the schema is not existed in the update schemas, add it
				if _, ok := su.updateSchemas[s.Name]; !ok {
					su.updateSchemas[s.Name] = s.Clone() // clone the schema to avoid changing the original schema
				}

				// rename the relation target schema name
				su.updateSchemas[s.Name].Fields[i].Relation.TargetSchemaName = newSchemaName
			}
		}
	}

	return nil
}

// applyRenameSchemaNamespace check if the schema namespace is renamed,
// if so, rename the schema namespace in the relation fields.
func (su *SchemaUpdate) applyRenameSchemaNamespace() {
	newSchemaNamespace := ""
	if su.currentSchema.Namespace != su.updateData.Data.Namespace {
		newSchemaNamespace = su.updateData.Data.Namespace
	}

	if newSchemaNamespace == "" {
		return
	}

	su.updateData.RenameTables = append(su.updateData.RenameTables, &db.RenameItem{
		Type: "table",
		From: su.currentSchema.Namespace,
		To:   newSchemaNamespace,
	})
}
