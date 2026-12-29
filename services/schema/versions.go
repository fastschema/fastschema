package schemaservice

import (
	"slices"

	"github.com/fastschema/fastschema/db"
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
