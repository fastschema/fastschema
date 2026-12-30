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
// name, also in the schemas of the other sides of relations. Otherwise the next version would have
// their values. The settings are the ones of the request.
func (su *SchemaUpdate) updateExcludedFields(settings *schema.SchemaVersions, renames *renamedNames) {
	for name, s := range su.updateSchemas {
		current, asked := su.currentSchema, settings
		if name != su.updateData.Data.Name {
			current, _ = su.currentSchemaBuilder.Schema(name)
			asked = current.Versions
		}
		if s.Versions != nil && asked != nil {
			s.Versions.Exclude = excludedFields(asked.Exclude, current, s, renames.fields[name])
		}
	}
}

// excludedFields returns the names after a change. Removed fields are forgotten, and unknown ones
// are left for the validation of the schema.
func excludedFields(asked []string, current, updated *schema.Schema, renames []*db.RenameItem) []string {
	exclude := []string{}
	add := func(name string) {
		if !slices.Contains(exclude, name) {
			exclude = append(exclude, name)
		}
	}
	for _, name := range asked {
		renamed := slices.IndexFunc(renames, func(item *db.RenameItem) bool { return item.From == name })
		switch {
		case !updated.HasField(name) && renamed >= 0:
			add(renames[renamed].To)
		case updated.HasField(name) || !current.HasField(name):
			add(name)
		}
	}
	if current.Versions == nil {
		return exclude
	}

	for _, item := range renames {
		field := current.Field(item.From)
		if field == nil {
			continue
		}
		// A new field can have the old name of a renamed one. Then both are excluded. The column of
		// a relation stands for the relation, and can stay as a field of its own.
		names := []string{item.From}
		if field.Relation != nil && field.Relation.HasFKs() {
			names = append(names, field.Relation.SourceColumn)
		}
		if slices.ContainsFunc(names, func(name string) bool {
			return slices.Contains(current.Versions.Exclude, name) && slices.Contains(asked, name)
		}) {
			for _, name := range names {
				if updated.HasField(name) {
					add(name)
				}
			}
			add(item.To)
		}
	}

	return exclude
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
