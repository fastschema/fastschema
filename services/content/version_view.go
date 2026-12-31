package contentservice

import (
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/expr"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/contentversion"
	"github.com/fastschema/fastschema/pkg/relationaccess"
	"github.com/fastschema/fastschema/schema"
	versionservice "github.com/fastschema/fastschema/services/version"
)

// versionView is a version, or the current state of a record, as the caller may see it.
type versionView struct {
	schema *schema.Schema
	record *entity.Entity    // all columns of the record as it is now
	values map[string]any    // by the field, null for an empty one
	stored map[string]any    // the same without getters
	hidden map[string]bool   // the fields that the caller cannot see
	other  map[string]string // the reasons for the other fields that have no value
}

// view applies to the data of a version what is applied to the record: the getters and the
// hooks of the queries with the caller, and the permissions for the related schemas. Fields
// that the schema or its versions do not have anymore are left out.
//
// A getter or a hook can need a field that versions do not have. So they get the record as it is
// now, with the values of the version over it.
//
// It has the IDs of files and of related records, but not these records. So there is no link
// to a private file in it.
func (cs *ContentService) view(c fs.Context, r *versionedRecord, data map[string]any, now *entity.Entity) (*versionView, error) {
	v := &versionView{
		schema: r.schema, record: now, values: map[string]any{}, stored: map[string]any{}, hidden: map[string]bool{}, other: map[string]string{},
	}
	access := relationaccess.New(c, cs.DB().SchemaBuilder())
	record := entity.New().SetIDField(r.schema.PrimaryKeyName())
	for pair := now.First(); pair != nil; pair = pair.Next() {
		record.Set(pair.Key, pair.Value)
	}
	columns, notStored := []*schema.Field{}, []*schema.Field{}
	for _, field := range r.schema.Fields {
		if !cs.versions.Stores(r.schema, field) {
			if !field.Type.IsRelationType() {
				notStored = append(notStored, field)
			} else if field.Getter != "" || !access.CanRead(field.Relation.TargetSchemaName) {
				v.hidden[field.Name] = true
			}
			continue
		}
		stored, ok := data[field.Name]
		if !ok {
			v.other[field.Name] = contentversion.SkippedNotInVersion
			continue
		}

		if field.Type.IsRelationType() {
			// A getter cannot tell what it does with a list of IDs.
			if field.Getter != "" || !access.CanRead(field.Relation.TargetSchemaName) {
				v.hidden[field.Name] = true
				continue
			}
			ids, err := cs.relatedIDs(field, stored)
			if err != nil {
				v.other[field.Name] = contentversion.SkippedType
				continue
			}
			v.values[field.Name], v.stored[field.Name] = ids, ids
			continue
		}

		value, err := versionservice.Value(field, stored)
		if err != nil {
			v.other[field.Name] = contentversion.SkippedType
			continue
		}
		columns = append(columns, field)
		v.stored[field.Name] = value
		if value != nil {
			record.Set(field.Name, value)
		} else { // as in a record that was read
			record.Delete(field.Name)
		}
	}

	shown, err := cs.asShown(c, r, record)
	if err != nil {
		return nil, err
	}
	for _, field := range columns {
		value, ok := shown.Data().Get(field.Name)
		if !ok && (v.stored[field.Name] != nil || field.Getter != "") {
			v.hidden[field.Name] = true
			continue
		}
		v.values[field.Name] = value
	}
	for _, field := range notStored {
		if _, ok := shown.Data().Get(field.Name); !ok && (now.Get(field.Name) != nil || field.Getter != "") {
			v.hidden[field.Name] = true
		}
	}

	return v, nil
}

// asShown returns a record as a query would.
func (cs *ContentService) asShown(c fs.Context, r *versionedRecord, record *entity.Entity) (*entity.Entity, error) {
	client := cs.DB()
	if err := r.schema.ApplyGetters(c, record, expr.Config{DB: func() expr.DBLike { return client }}); err != nil {
		return nil, queryError(err)
	}

	records := []*entity.Entity{record}
	option := &db.QueryOption{Schema: r.schema, Limit: 1, Predicates: &[]*db.Predicate{db.EQ(r.schema.PrimaryKeyName(), r.id)}}
	if hooks := client.Hooks(); hooks != nil {
		for _, hook := range hooks.PostDBQuery {
			var err error
			if records, err = hook(c, option, records); err != nil {
				return nil, queryError(err)
			}
		}
	}
	if len(records) != 1 || records[0] == nil {
		return nil, errNoRecord("The record does not exist")
	}

	return records[0], nil
}

// currentView is the record as it is now. A getter can hide a field because of the value of
// another one, so what it hides now must not be visible in an older version.
func (cs *ContentService) currentView(c fs.Context, r *versionedRecord) (*versionView, error) {
	current, err := cs.versions.Current(c, r.schema, r.id)
	if err != nil {
		return nil, queryError(err)
	}
	if current == nil {
		return nil, errNoRecord("The record does not exist")
	}

	return cs.view(c, r, current.Values, current.Stored)
}

// without returns the values that the other view does not hide, and the names of fields that
// the caller can see but that have no value.
func (v *versionView) without(current *versionView) (map[string]any, []*contentversion.Skipped) {
	values, skipped := map[string]any{}, []*contentversion.Skipped{}
	for _, field := range v.schema.Fields {
		name := field.Name
		if v.hidden[name] || current.hidden[name] {
			continue
		}
		if value, ok := v.values[name]; ok {
			values[name] = value
		} else if reason, ok := v.other[name]; ok {
			skipped = append(skipped, &contentversion.Skipped{Field: name, Reason: reason})
		}
	}

	return values, skipped
}

// compareViews returns the fields with another value. A field without a value on one side is
// not a change, because nobody knows the value.
func compareViews(s *schema.Schema, before, after, current *versionView) *contentversion.Changes {
	result := &contentversion.Changes{Changes: map[string]*contentversion.Change{}, Changed: []string{}}
	for _, field := range s.Fields {
		name := field.Name
		if before.hidden[name] || after.hidden[name] || current.hidden[name] {
			continue
		}
		previous, inBefore := before.values[name]
		next, inAfter := after.values[name]
		switch {
		case inBefore && inAfter:
			if !equalJSON(previous, next) {
				result.Changes[name] = &contentversion.Change{Old: previous, New: next}
				result.Changed = append(result.Changed, name)
			}
		case before.other[name] != "":
			result.Skipped = append(result.Skipped, &contentversion.Skipped{Field: name, Reason: before.other[name]})
		case after.other[name] != "":
			result.Skipped = append(result.Skipped, &contentversion.Skipped{Field: name, Reason: after.other[name]})
		}
	}

	return result
}

// relatedIDs converts the IDs of a many-to-many relation to the type of the key.
func (cs *ContentService) relatedIDs(field *schema.Field, stored any) ([]any, error) {
	target, err := cs.DB().SchemaBuilder().Schema(field.Relation.TargetSchemaName)
	if err != nil {
		return nil, err
	}
	key, list := target.PrimaryField(), []any{}
	values, ok := stored.([]any)
	if !ok || key == nil {
		return nil, schema.ErrInvalidFieldValue(field.Name, stored)
	}
	for _, value := range values {
		id, err := versionservice.Value(key, value)
		if err != nil {
			return nil, err
		}
		list = append(list, id)
	}

	return list, nil
}
