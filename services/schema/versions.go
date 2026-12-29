package schemaservice

import (
	"fmt"
	"slices"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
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

// keepVersionKeys keeps the history of the fields that get another name, see schema.VersionKey.
func (su *SchemaUpdate) keepVersionKeys() {
	renames := map[string]map[string]string{}
	rename := func(schemaName, from, to string) {
		if renames[schemaName] == nil {
			renames[schemaName] = map[string]string{}
		}
		renames[schemaName][to] = from
	}
	for _, item := range su.updateData.RenameFields {
		rename(su.updateData.Data.Name, item.From, item.To)
		// The other side of a relation can get another name too.
		before, after := su.currentSchema.Field(item.From), su.updateData.Data.Field(item.To)
		if before != nil && after != nil && before.Relation != nil && after.Relation != nil &&
			before.Relation.TargetFieldName != after.Relation.TargetFieldName {
			rename(after.Relation.TargetSchemaName, before.Relation.TargetFieldName, after.Relation.TargetFieldName)
		}
	}

	for name, s := range su.updateSchemas {
		current := su.currentSchema
		if name != su.updateData.Data.Name {
			current, _ = su.currentSchemaBuilder.Schema(name)
		}
		s.KeepVersionKeys(current, renames[name])
	}
}

// warnAboutOldVersions is for versions that are turned on. The names that the fields had in the
// meantime are not known, so versions from before that can have values of other fields.
func (ss *SchemaService) warnAboutOldVersions(c fs.Context, s *schema.Schema) {
	if s.Versions == nil || !versionservice.HasTable(c, ss.app.DB(), s.Namespace) {
		return
	}
	c.Logger().Warn(fmt.Sprintf(
		"The table %s still has versions of its records from before. If a field got another name since then, delete them: "+
			"fastschema content versions purge %s", s.Namespace, s.Name,
	))
}
