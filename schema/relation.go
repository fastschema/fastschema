package schema

import (
	"fmt"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/utils"
)

// Relation describes how two schemas are connected.
type Relation struct {
	BackRef          *Relation `json:"-"` // back reference relation
	Name             string    `json:"-"` // relation name: auto generated
	SourceSchemaName string    `json:"-"` // the source schema name
	SourceFieldName  string    `json:"-"` // the source schema field name

	TargetSchemaName string `json:"schema"`          // the target schema name
	TargetFieldName  string `json:"field,omitempty"` // the target schema field name

	Type  RelationType `json:"type"`            // the relation type: o2o, o2m, m2m
	Owner bool         `json:"owner,omitempty"` // the relation owner: true, false
	// OnDelete specifies the action to take on delete
	// e.g., "NO ACTION", "RESTRICT", "CASCADE", "SET NULL", "SET DEFAULT".
	// Only used for O2O/O2M non-owner side
	OnDelete ReferenceOptionType `json:"on_delete,omitempty"`

	// OnUpdate specifies the action to take on update
	// e.g., "NO ACTION", "RESTRICT", "CASCADE", "SET NULL", "SET DEFAULT".
	// Only used for O2O/O2M non-owner side
	OnUpdate ReferenceOptionType `json:"on_update,omitempty"`

	// SourceColumn is the FK column name in the source schema table
	// (for O2O/O2M non-owner side)
	// or the column referencing the target schema's PK
	// in the M2M junction table.
	SourceColumn string `json:"source_column,omitempty"`
	// TargetColumn optionally specifies the referenced column on the target schema
	// for FK relations. For M2M relations it continues to describe the junction
	// column that references the source schema's primary key.
	TargetColumn string `json:"target_column,omitempty"`

	// The names that were not set by the user. They depend on the names of the
	// fields, so they are not part of clones and files.
	sourceColumnGenerated  bool
	targetColumnGenerated  bool
	junctionTableGenerated bool

	// The actions that were not set by the user. They depend on Optional.
	onDeleteGenerated bool
	onUpdateGenerated bool

	// JunctionTable is the junction table name for m2m relation
	JunctionTable   string    `json:"junction_table,omitempty"`
	Optional        bool      `json:"optional"`
	FKFields        []*Field  `json:"-"`
	RelationSchemas []*Schema `json:"-"` // for m2m relation
	JunctionSchema  *Schema   `json:"-"` // for m2m relation
}

// Init initialize the relation
func (r *Relation) Init(schema *Schema, relationSchema *Schema, f *Field) *Relation {
	r.Optional = f.Optional
	r.SourceFieldName = f.Name
	r.SourceSchemaName = schema.Name
	r.Name = fmt.Sprintf(
		"%s.%s-%s.%s",
		schema.Name,
		f.Name,
		r.TargetSchemaName,
		r.TargetFieldName,
	)

	if r.HasFKs() && !r.OnDelete.Valid() {
		r.OnDelete, r.onDeleteGenerated = r.defaultOnDeleteOption(), true
	}

	if r.HasFKs() && !r.OnUpdate.Valid() {
		r.OnUpdate, r.onUpdateGenerated = r.defaultOnUpdateOption(), true
	}

	if r.HasFKs() {
		targetPrimary := entity.FieldID
		if relationSchema != nil {
			if pk := relationSchema.PrimaryKeyName(); pk != "" {
				targetPrimary = pk
			}
		}

		setGenerated(&r.SourceColumn, &r.sourceColumnGenerated, fmt.Sprintf("%s_%s", r.SourceFieldName, targetPrimary))

		if !r.Type.IsM2M() {
			setGenerated(&r.TargetColumn, &r.targetColumnGenerated, targetPrimary)
		}
	}

	return r
}

// setGenerated sets a name that the user did not set.
func setGenerated(name *string, generated *bool, value string) {
	if *name == "" {
		*name = value
		*generated = true
	}
}

// KeepNames completes the relation of an updated field with the names of its
// current relation in the database. Clients can send names that were generated
// for the current relation, or leave out names that they do not know.
//
// Both sides of a many-to-many relation use the same names, so it reports an error
// if one of them was changed.
func (r *Relation) KeepNames(current *Relation) error {
	if r == nil || current == nil || r.Type != current.Type || r.Owner != current.Owner {
		return nil
	}

	for _, name := range []struct {
		updated   *string
		current   string
		generated bool
	}{
		{&r.SourceColumn, current.SourceColumn, current.sourceColumnGenerated},
		{&r.TargetColumn, current.TargetColumn, current.targetColumnGenerated},
		{&r.JunctionTable, current.JunctionTable, current.junctionTableGenerated},
	} {
		if name.generated && *name.updated == name.current {
			*name.updated = ""
		} else if !name.generated && *name.updated == "" {
			*name.updated = name.current
		}

		if r.Type.IsM2M() && *name.updated != "" && *name.updated != name.current {
			return fmt.Errorf(
				"the junction table and its columns cannot be changed from '%s' to '%s' after a relation is created",
				name.current, *name.updated,
			)
		}
	}

	return nil
}

// Clone clone the relation
func (r *Relation) Clone() *Relation {
	if r == nil {
		return nil
	}

	// Skip clone auto generated fields
	newRelation := &Relation{
		Name:             r.Name,
		SourceSchemaName: r.SourceSchemaName,
		SourceFieldName:  r.SourceFieldName,

		TargetSchemaName: r.TargetSchemaName,
		TargetFieldName:  r.TargetFieldName,

		Type:     r.Type,
		Owner:    r.Owner,
		Optional: r.Optional,
	}

	if !r.onDeleteGenerated {
		newRelation.OnDelete = r.OnDelete
	}
	if !r.onUpdateGenerated {
		newRelation.OnUpdate = r.OnUpdate
	}

	if !r.sourceColumnGenerated {
		newRelation.SourceColumn = r.SourceColumn
	}
	if !r.targetColumnGenerated {
		newRelation.TargetColumn = r.TargetColumn
	}
	if !r.junctionTableGenerated {
		newRelation.JunctionTable = r.JunctionTable
	}

	return newRelation
}

func (r *Relation) defaultOnDeleteOption() ReferenceOptionType {
	if r.Optional {
		return SetNull
	}

	return NoAction
}

// OnDeleteOption returns the effective on delete option for relations with FKs.
func (r *Relation) OnDeleteOption() ReferenceOptionType {
	if !r.HasFKs() {
		return ReferenceOptionTypeInvalid
	}

	if r.OnDelete.Valid() {
		return r.OnDelete
	}

	return r.defaultOnDeleteOption()
}

func (r *Relation) defaultOnUpdateOption() ReferenceOptionType {
	return NoAction
}

// OnUpdateOption returns the effective on update option for relations with FKs.
func (r *Relation) OnUpdateOption() ReferenceOptionType {
	if !r.HasFKs() {
		return ReferenceOptionTypeInvalid
	}

	if r.OnUpdate.Valid() {
		return r.OnUpdate
	}

	return r.defaultOnUpdateOption()
}

// GetBackRefName get the back reference name
func (r *Relation) GetBackRefName() string {
	return fmt.Sprintf(
		"%s.%s-%s.%s",
		r.TargetSchemaName,
		r.TargetFieldName,
		r.SourceSchemaName,
		r.SourceFieldName,
	)
}

// IsSameType check if the relation is same type
func (r *Relation) IsSameType() bool {
	return r.SourceSchemaName == r.TargetSchemaName
}

// IsBidi check if the relation is bidirectional
func (r *Relation) IsBidi() bool {
	return r.IsSameType() && r.SourceFieldName == r.TargetFieldName
}

// HasFKs check if the relation has foreign keys
func (r *Relation) HasFKs() bool {
	isO2OTwoTypeNotOwner := r.Type.IsO2O() && !r.IsSameType() && !r.Owner
	isO2OSameTypeRecursiveNotOwner := r.Type.IsO2O() && r.IsSameType() && !r.IsBidi() && !r.Owner
	isO2OBidi := r.Type.IsO2O() && r.IsBidi()
	isO2mNotOwner := r.Type.IsO2M() && !r.Owner
	return isO2OTwoTypeNotOwner || isO2OSameTypeRecursiveNotOwner || isO2mNotOwner || isO2OBidi
}

// CreateFKField create the foreign key fields
func (r *Relation) CreateFKField(targetField *Field) (*Field, error) {
	if !r.HasFKs() {
		return nil, nil
	}

	if targetField == nil {
		targetFieldName := utils.If(r.TargetColumn == "", entity.FieldID, r.TargetColumn)
		return nil, RelationFKTargetNotFound(r.SourceSchemaName, r.SourceFieldName, targetFieldName)
	}

	fkField := cloneReferenceField(targetField, r.SourceColumn)
	if fkField == nil {
		return nil, RelationFKCloneFailed(r.SourceSchemaName, r.SourceFieldName)
	}

	fkField.IsSystemField = true
	fkField.Immutable = true
	fkField.Unique = r.Type.IsO2O()
	fkField.Optional = r.Optional

	if fkField.DB == nil {
		fkField.DB = &FieldDB{}
	}

	fkField.DB.Increment = false
	fkField.DB.Key = utils.If(r.Type.IsO2O(), DBUniqueKey, DBEmptyKey)

	if err := fkField.Init(); err != nil {
		return nil, err
	}

	return fkField, nil
}

func NewRelationNodeError(schema *Schema, field *Field) error {
	return RelationTargetNotFound(schema.Name, field.Name, field.Relation.TargetSchemaName)
}

func NewRelationBackRefError(relation *Relation) error {
	return RelationBackRefMissing(
		relation.SourceSchemaName,
		relation.SourceFieldName,
		relation.TargetSchemaName,
		relation.TargetFieldName,
		relation.Type,
	)
}
