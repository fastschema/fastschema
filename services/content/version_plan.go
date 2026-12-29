package contentservice

import (
	"maps"
	"slices"
	"unicode/utf8"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/contentversion"
	"github.com/fastschema/fastschema/schema"
	versionservice "github.com/fastschema/fastschema/services/version"
)

// restorePlan is what a restore changes.
type restorePlan struct {
	payload  *entity.Entity
	values   map[string]any // what the restored fields have after it
	restored []string
	skipped  []*contentversion.Skipped
}

func (p *restorePlan) skip(field, reason string) {
	p.skipped = append(p.skipped, &contentversion.Skipped{Field: field, Reason: reason})
}

// set restores a field. The key of its value in the payload is another one for a column of a
// relation.
func (p *restorePlan) set(field, key string, value, payload any) {
	p.restored = append(p.restored, field)
	p.values[field] = value
	p.payload.Set(key, payload)
}

// planRestore compares the data of a version with the record. The names are nil for all fields,
// and the removed ones are in the version, but not in the schema.
func (cs *ContentService) planRestore(
	c fs.Context,
	record *versionedRecord,
	data map[string]any,
	removed []string,
	names map[string]bool,
) (*restorePlan, error) {
	stored, err := cs.versions.Current(c, record.schema, record.id)
	if err != nil {
		return nil, queryError(err)
	}
	if stored == nil {
		return nil, errNoRecord("The record does not exist")
	}
	version, err := cs.view(c, record, data, stored.Stored)
	if err != nil {
		return nil, err
	}
	current, err := cs.view(c, record, stored.Values, stored.Stored)
	if err != nil {
		return nil, err
	}

	plan := &restorePlan{payload: entity.New(), values: map[string]any{}, restored: []string{}, skipped: []*contentversion.Skipped{}}
	wanted := func(name string) bool { return names == nil || names[name] }
	for _, name := range removed {
		if wanted(name) {
			plan.skip(name, contentversion.SkippedRemoved)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(data)) {
		if wanted(name) && !cs.versions.Stores(record.schema, record.schema.Field(name)) {
			plan.skip(name, contentversion.SkippedExcluded)
		}
	}
	for _, field := range record.schema.Fields {
		name := field.Name
		if !wanted(name) {
			continue
		}
		if !cs.versions.Stores(record.schema, field) {
			if _, ok := data[name]; !ok && names != nil {
				plan.skip(name, contentversion.SkippedNotInVersion)
			}
			continue
		}
		if version.hidden[name] || current.hidden[name] {
			plan.skip(name, contentversion.SkippedHidden)
			continue
		}
		if reason := version.other[name]; reason != "" {
			plan.skip(name, reason)
			continue
		}

		if err := cs.planField(c, record, plan, field, version.stored[name], current.stored[name]); err != nil {
			return nil, err
		}
	}

	return plan, nil
}

func (cs *ContentService) planField(
	c fs.Context,
	record *versionedRecord,
	plan *restorePlan,
	field *schema.Field,
	value, current any,
) error {
	if equalJSON(value, current) {
		return nil
	}
	if field.Type.IsRelationType() {
		return cs.planLinks(c, plan, field, value.([]any), current)
	}
	if relation := relationOfColumn(record.schema, field.Name); relation != nil {
		return cs.planReference(c, plan, field, relation, value, current)
	}
	if !fits(field, value) {
		plan.skip(field.Name, contentversion.SkippedInvalid)
		return nil
	}
	plan.set(field.Name, field.Name, value, value)

	return nil
}

// planLinks plans the change of a many-to-many relation.
func (cs *ContentService) planLinks(c fs.Context, plan *restorePlan, field *schema.Field, value []any, current any) error {
	linked := map[string]bool{}
	currentIDs, _ := current.([]any)
	for _, id := range currentIDs {
		linked[versionservice.RecordKey(id)] = true
	}
	added := slices.DeleteFunc(slices.Clone(value), func(id any) bool { return linked[versionservice.RecordKey(id)] })
	target, err := cs.DB().SchemaBuilder().Schema(field.Relation.TargetSchemaName)
	if err != nil {
		return queryError(err)
	}
	existing, err := cs.versions.Existing(c, target, target.PrimaryKeyName(), added)
	if err != nil {
		return queryError(err)
	}

	ids := slices.DeleteFunc(slices.Clone(value), func(id any) bool {
		key := versionservice.RecordKey(id)
		return !linked[key] && !existing[key]
	})
	if len(ids) < len(value) {
		plan.skip(field.Name, contentversion.SkippedRelated)
	}
	if equalJSON(ids, currentIDs) {
		return nil
	}
	if len(ids) == 0 {
		plan.set(field.Name, field.Name, ids, entity.New().Set("$clear", true))
		return nil
	}
	records := make([]*entity.Entity, 0, len(ids))
	for _, id := range ids {
		records = append(records, entity.New().Set(target.PrimaryKeyName(), id))
	}
	plan.set(field.Name, field.Name, ids, records)

	return nil
}

// planReference plans the change of a relation to a single record. The payload has the
// relation and not its column, like the one of any client.
func (cs *ContentService) planReference(
	c fs.Context,
	plan *restorePlan,
	column, relation *schema.Field,
	value, current any,
) error {
	if value != nil {
		target, err := cs.DB().SchemaBuilder().Schema(relation.Relation.TargetSchemaName)
		if err != nil {
			return queryError(err)
		}
		key := relation.Relation.TargetColumn
		if key == "" {
			key = target.PrimaryKeyName()
		}
		existing, err := cs.versions.Existing(c, target, key, []any{value})
		if err != nil {
			return queryError(err)
		}
		if existing[versionservice.RecordKey(value)] {
			plan.set(column.Name, relation.Name, value, entity.New().Set(key, value))
			return nil
		}

		plan.skip(column.Name, contentversion.SkippedRelated)
		if current == nil || !column.Optional {
			return nil
		}
	} else if !column.Optional {
		plan.skip(column.Name, contentversion.SkippedInvalid)
		return nil
	}
	plan.set(column.Name, relation.Name, nil, entity.New().Set("$clear", true))

	return nil
}

// relationOfColumn returns the relation that a foreign key column belongs to, or nil.
func relationOfColumn(s *schema.Schema, column string) *schema.Field {
	for _, field := range s.Fields {
		if field.Relation != nil && field.Relation.HasFKs() && field.Relation.SourceColumn == column {
			return field
		}
	}

	return nil
}

// fits reports whether the field still accepts the value.
func fits(field *schema.Field, value any) bool {
	if value == nil {
		return field.Optional
	}
	text, isText := value.(string)
	if field.Type == schema.TypeEnum && !slices.ContainsFunc(field.Enums, func(e *schema.FieldEnum) bool { return e.Value == text }) {
		return false
	}
	if isText && field.Type == schema.TypeString && field.Size > 0 && int64(utf8.RuneCountInString(text)) > field.Size {
		return false
	}

	return len(field.CheckValue(value)) == 0
}

// storedValue converts a value of a version to the type of the field.
func (cs *ContentService) storedValue(field *schema.Field, stored any) (any, error) {
	if field.Type.IsRelationType() {
		return cs.relatedIDs(field, stored)
	}

	return versionservice.Value(field, stored)
}
