package schemaservice

import (
	"fmt"
	"slices"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
	versionservice "github.com/fastschema/fastschema/services/version"
)

// updateExcludedFields keeps the fields that versions must not store when they get another
// name. Otherwise the next version would have their values. Removed fields are forgotten,
// and unknown ones are left for the validation of the schema.
func (su *SchemaUpdate) updateExcludedFields() {
	data := su.updateData.Data
	if data.Versions == nil {
		return
	}

	exclude := []string{}
	for _, name := range data.Versions.Exclude {
		renamed := slices.IndexFunc(su.updateData.RenameFields, func(item *db.RenameItem) bool { return item.From == name })
		switch {
		case !data.HasField(name) && renamed >= 0:
			name = su.updateData.RenameFields[renamed].To
		case !data.HasField(name) && su.currentSchema.HasField(name):
			continue
		}
		if !slices.Contains(exclude, name) {
			exclude = append(exclude, name)
		}
	}
	// A new field can have the old name of a renamed one. Then both are excluded.
	if su.currentSchema.Versions != nil {
		for _, item := range su.updateData.RenameFields {
			if slices.Contains(su.currentSchema.Versions.Exclude, item.From) && slices.Contains(data.Versions.Exclude, item.From) &&
				!slices.Contains(exclude, item.To) {
				exclude = append(exclude, item.To)
			}
		}
	}
	data.Versions.Exclude = exclude
}

// renamedNames returns the renames that the request asks for, with those of the other sides of
// relations.
func (su *SchemaUpdate) renamedNames() *renamedNames {
	name := su.updateData.Data.Name
	names := &renamedNames{schemas: map[string]string{su.currentSchema.Name: name}, fields: map[string][]*db.RenameItem{}}
	for _, item := range su.updateData.RenameFields {
		names.fields[name] = append(names.fields[name], item)
		before, after := su.currentSchema.Field(item.From), su.updateData.Data.Field(item.To)
		if before != nil && after != nil && before.Relation != nil && after.Relation != nil &&
			before.Relation.TargetFieldName != after.Relation.TargetFieldName {
			target := after.Relation.TargetSchemaName
			names.fields[target] = append(names.fields[target],
				&db.RenameItem{From: before.Relation.TargetFieldName, To: after.Relation.TargetFieldName})
		}
	}

	return names
}

// keepVersionKeys keeps the history of the fields that get another name, see schema.VersionKey.
func (su *SchemaUpdate) keepVersionKeys(renames *renamedNames) {
	for name, s := range su.updateSchemas {
		current := su.currentSchema
		if name != su.updateData.Data.Name {
			current, _ = su.currentSchemaBuilder.Schema(name)
		}
		s.KeepVersionKeys(current, renames.formerNames(name))
	}
	if su.hasOldVersions {
		su.updateData.Data.FillVersionKeys(true, su.currentSchema)
	}
}

// checkVersionAccess refuses to turn versions on, or to exclude more fields, if a field has a getter.
// For the field that a version does not have, the getter gets the value of today. If it depends on
// this field, it would show an older value that it had to hide.
func checkVersionAccess(current, updated *schema.Schema, renameFields []*db.RenameItem) error {
	getter := slices.IndexFunc(current.Fields, func(field *schema.Field) bool { return field.Getter != "" })
	if updated.Versions == nil || getter < 0 {
		return nil
	}
	if current.Versions == nil {
		return errors.Forbidden("Only root users can turn on versions, because the field %s has a getter", current.Fields[getter].Name)
	}
	for _, name := range updated.Versions.Exclude {
		former := name
		for _, rename := range renameFields {
			if rename != nil && rename.To == name {
				former = rename.From
			}
		}
		if !slices.Contains(current.Versions.Exclude, former) {
			return errors.Forbidden(
				"Only root users can exclude the field %s from versions, because the field %s has a getter", name, current.Fields[getter].Name)
		}
	}

	return nil
}

// checkVersionKeys refuses keys in a schema for a table that has versions, unless the user is a
// root user. With the key of a field that has a getter, the values would be those of another field.
func (ss *SchemaService) checkVersionKeys(c fs.Context, s *schema.Schema) error {
	if s.Versions == nil || len(s.Versions.Keys) == 0 || c.User().IsRoot() {
		return nil
	}
	if hasVersions, err := ss.hasOldVersions(c, s, nil); err != nil || !hasVersions {
		return err
	}

	return errors.Forbidden("Only root users can set versions.keys, because the table %s has versions already", s.Namespace)
}

// setVersionKeys gives the fields of a new schema their keys, and reports whether its table has
// versions already.
func (ss *SchemaService) setVersionKeys(c fs.Context, s *schema.Schema) (bool, error) {
	hasVersions, err := ss.hasOldVersions(c, s, nil)
	if err == nil {
		s.FillVersionKeys(hasVersions, nil)
	}

	return hasVersions, err
}

// hasOldVersions reports whether the versions of a schema are turned on, and its table has some from
// before. The current schema is nil for a new one.
func (ss *SchemaService) hasOldVersions(c fs.Context, s, current *schema.Schema) (bool, error) {
	if s.Versions == nil || current != nil && current.Versions != nil {
		return false, nil
	}
	tables := []string{s.Namespace}
	if current != nil {
		tables = append(tables, current.Namespace)
	}
	for _, table := range tables {
		has, err := versionservice.HasTable(c, ss.app.DB(), table)
		if err != nil {
			return false, errors.InternalServerError().Wrap(err)
		}
		if has {
			return true, nil
		}
	}

	return false, nil
}

func warnAboutOldVersions(c fs.Context, s *schema.Schema) {
	c.Logger().Warn(fmt.Sprintf(
		"The table %s still has versions of its records from before. Fields whose keys were not in the schema show no values of them. "+
			"To delete all versions of the table: fastschema content versions purge %s", s.Namespace, s.Name,
	))
}
