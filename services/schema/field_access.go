package schemaservice

import (
	"math"
	"reflect"
	"slices"
	"strings"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
)

// renamedNames are the names that schemas and their fields get in a change.
type renamedNames struct {
	schemas map[string]string           // the new names by the former ones
	fields  map[string][]*db.RenameItem // by the new name of the schema
}

func (r *renamedNames) schema(name string) string {
	if renamed, ok := r.schemas[name]; ok {
		return renamed
	}

	return name
}

// formerNames returns the former names of the fields of a schema by the new ones.
func (r *renamedNames) formerNames(schemaName string) map[string]string {
	names := map[string]string{}
	for _, item := range r.fields[schemaName] {
		names[item.To] = item.From
	}

	return names
}

// fieldChanges compares the fields of the current and the updated schemas.
type fieldChanges struct {
	*renamedNames

	current, updated *schema.Builder
	stores           func(s *schema.Schema, field *schema.Field) bool // whether versions have the field
}

// checkFields refuses the changes of fields that only root users may do. A request can also change
// the fields of other schemas: those that have a relation to its schema.
func (ss *SchemaService) checkFields(c fs.Context, current, updated *schema.Builder, renames *renamedNames) error {
	if c.User().IsRoot() {
		return nil
	}

	changes := &fieldChanges{renamedNames: renames, current: current, updated: updated, stores: ss.versions.Stores}
	for _, before := range current.Schemas() {
		after, err := updated.Schema(renames.schema(before.Name))
		if err != nil {
			continue // checkDeleteAccess is for a removed schema.
		}
		if err := changes.checkExpressions(before, after); err != nil {
			return err
		}
		if err := changes.checkGetters(before, after); err != nil {
			return err
		}
	}

	return nil
}

// checkExpressions protects the fields that have a setter or a getter, or whose column has one.
func (fc *fieldChanges) checkExpressions(before, after *schema.Schema) error {
	for _, field := range before.Fields {
		relation := field.Relation
		if !hasExpression(field) && (relation == nil || !relation.HasFKs() || !columnHasExpression(before, relation.SourceColumn)) {
			continue
		}
		next := after.Field(field.Name)
		if next == nil || next.Setter != field.Setter || next.Getter != field.Getter || relation != nil && !fc.isSame(field, next) {
			return errors.Forbidden("Only root users can change the field %s of the schema %s, because it or its column has a setter or a getter",
				field.Name, before.Name)
		}
	}

	return nil
}

// isBuiltIn reports whether FastSchema itself has the schema. Its getters do not use the relations
// that apps add, for example to the users.
func isBuiltIn(s *schema.Schema) bool {
	return s.IsSystemSchema && slices.ContainsFunc(fs.SystemSchemaTypes, func(value any) bool {
		builtIn, err := schema.CreateSchema(value)
		return err == nil && builtIn.Name == s.Name
	})
}

// checkGetters protects all fields of a schema that has a field with a getter. A getter can use the
// other fields of the record, and nobody knows which ones, so it can be any of them. For a field
// without a value in a version, it gets the value of today.
func (fc *fieldChanges) checkGetters(before, after *schema.Schema) error {
	getter := slices.IndexFunc(before.Fields, func(field *schema.Field) bool { return field.Getter != "" })
	if getter < 0 || isBuiltIn(before) {
		return nil
	}
	name := before.Fields[getter].Name
	if before.Versions == nil && after.Versions != nil {
		return errors.Forbidden("Only root users can turn on versions, because the field %s has a getter", name)
	}

	for _, field := range before.Fields {
		next := after.Field(field.Name)
		if next == nil || !fc.isSame(field, next) || canChangeValues(field, next) || fc.isRenamed(before, after, field.Name) {
			return errors.Forbidden("Only root users can rename or remove the field %s of the schema %s, change its type, its relation or settings that "+
				"can change stored values, or give another field its name, because the field %s has a getter, which can use it", field.Name, before.Name, name)
		}
		if after.Versions != nil && fc.isStored(before, field) && !fc.isStored(after, next) {
			return errors.Forbidden("Only root users can exclude the field %s of the schema %s from versions, because the field %s has a getter, "+
				"which can use it", field.Name, before.Name, name)
		}
	}

	return nil
}

// canChangeValues reports whether a migration to the settings of a field can change its stored
// values. A required field gets a value where it had none, and a column can lose values that do not
// fit anymore.
func canChangeValues(before, after *schema.Field) bool {
	return before.Optional && !after.Optional || columnSize(after) < columnSize(before) || !reflect.DeepEqual(before.DB.Clone(), after.DB.Clone()) ||
		slices.ContainsFunc(before.Enums, func(enum *schema.FieldEnum) bool {
			return !slices.ContainsFunc(after.Enums, func(other *schema.FieldEnum) bool { return other.Value == enum.Value })
		})
}

// columnSize returns the size of a column. Without one, it is the default of MySQL, because the
// other databases have no limit.
func columnSize(field *schema.Field) int64 {
	if field.Size > 0 {
		return field.Size
	}
	switch field.Type {
	case schema.TypeString:
		return 255
	case schema.TypeBytes:
		return math.MaxUint16
	case schema.TypeText:
		return math.MaxInt32
	}

	return 0
}

// isStored reports whether versions have the value of a field, which is the column for a relation
// to a single record.
func (fc *fieldChanges) isStored(s *schema.Schema, field *schema.Field) bool {
	if field.Relation != nil && field.Relation.HasFKs() {
		field = s.Field(field.Relation.SourceColumn)
	}

	return field != nil && fc.stores(s, field)
}

// isSame reports whether a field has the same type, and the same relation.
func (fc *fieldChanges) isSame(before, after *schema.Field) bool {
	x, y := before.Relation, after.Relation
	if before.Type != after.Type || (x == nil) != (y == nil) {
		return false
	}
	if x == nil {
		return true
	}

	return x.Type == y.Type && x.Owner == y.Owner && fc.schema(x.TargetSchemaName) == y.TargetSchemaName &&
		fc.targetField(x) == y.TargetFieldName && (!x.HasFKs() || x.SourceColumn == y.SourceColumn && x.TargetColumn == y.TargetColumn)
}

// targetField returns the new name of the other side of a relation. It is empty if another field
// takes the name.
func (fc *fieldChanges) targetField(relation *schema.Relation) string {
	name := relation.TargetFieldName
	before, _ := fc.current.Schema(relation.TargetSchemaName)
	after, _ := fc.updated.Schema(fc.schema(relation.TargetSchemaName))
	if before == nil || after == nil {
		return name
	}

	open := fc.open(before, after)
	for to, from := range open {
		if from == name {
			return to
		}
	}
	if _, isTaken := open[name]; isTaken {
		return ""
	}

	return name
}

// open returns the former names of the fields that a change renames by the new ones, without the
// renames that are done, because the request is sent again. If a name occurs twice, nobody knows
// which ones are, and it returns all.
func (fc *fieldChanges) open(before, after *schema.Schema) map[string]string {
	names, former := fc.formerNames(after.Name), map[string]bool{}
	for _, name := range names {
		former[name] = true
	}
	if count := len(fc.fields[after.Name]); len(names) != count || len(former) != count {
		return names
	}

	return after.OpenRenames(before, names)
}

// isRenamed reports whether a rename concerns the name of a field, or a new field has it in another
// case. Not every database distinguishes upper and lower case in the names of columns.
func (fc *fieldChanges) isRenamed(before, after *schema.Schema, name string) bool {
	if schema.TakesName(name, fc.formerNames(after.Name), before.Field, after.Field) {
		return true
	}
	open := fc.open(before, after)
	for _, item := range fc.fields[after.Name] {
		if !strings.EqualFold(item.From, name) && !strings.EqualFold(item.To, name) || strings.EqualFold(item.From, item.To) {
			continue
		}
		if _, isOpen := open[item.To]; isOpen || item.From != name && item.To != name {
			return true
		}
	}

	return slices.ContainsFunc(after.Fields, func(field *schema.Field) bool {
		return field.Name != name && strings.EqualFold(field.Name, name) && before.Field(field.Name) == nil
	})
}
