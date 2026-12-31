package entdbadapter

import (
	"fmt"
	"strings"

	"github.com/fastschema/fastschema/schema"
)

// StoredTable is a table of the schemas with the fields that have a column.
type StoredTable struct {
	Name   string
	Schema string // the name, for the table of a relation, too
	Fields []*schema.Field
	// Sequence is the primary key if its values are numbers of the database, or empty.
	Sequence string
}

// StoredTables returns the tables of the schemas, with those of many-to-many relations.
func (d *Adapter) StoredTables() ([]*StoredTable, error) {
	tables, names := []*StoredTable{}, map[string]string{}
	for _, model := range d.models {
		table := &StoredTable{Name: model.entTable.Name, Schema: model.name}
		key := strings.ToLower(table.Name)
		if other, ok := names[key]; ok {
			return nil, fmt.Errorf("the schemas %s and %s have the same table %s", other, model.name, table.Name)
		}
		names[key] = model.name

		for _, column := range model.columns {
			if column.entColumn == nil {
				continue
			}
			table.Fields = append(table.Fields, column.field)
			if column.entColumn == model.entPrimaryColumn && column.entColumn.Increment && column.field.Type.IsInteger() {
				table.Sequence = column.field.Name
			}
		}
		tables = append(tables, table)
	}

	return tables, nil
}

// IntegerRange returns the integers that the column of a field can hold.
func IntegerRange(dialectName string, fieldType schema.FieldType) schema.IntegerColumn {
	return integerColumn(dialectName, fieldType)
}
