package entdbadapter

import (
	"context"
	"fmt"
	"strings"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	atlasSchema "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
)

// maxTableNameLength is the limit of PostgreSQL, which cuts longer names.
const maxTableNameLength = 63

// planJunctions returns the changes that rename the junction tables of removed
// relations if a new relation needs their name. A removed relation keeps its
// table, but its links have no meaning for a relation with another schema, and
// often not even the type of its IDs.
//
// It also returns the names of these tables.
func (d *Adapter) planJunctions(
	ctx context.Context,
	managed *managedObjects,
	changes *db.Changes,
) ([]atlasSchema.Change, []string, error) {
	newNames, oldNames := map[string]string{}, map[string]string{}
	for _, c := range changes.RenameTables {
		newNames[c.From], oldNames[c.To] = c.To, c.From
	}

	junctions, names := []*Model{}, []string{}
	for _, m := range d.models {
		if m.schema.IsJunctionSchema {
			junctions = append(junctions, m)
			names = append(names, m.entTable.Name)
			if from, ok := oldNames[m.entTable.Name]; ok {
				names = append(names, from)
			}
		}
	}
	if len(junctions) == 0 {
		return nil, nil, nil
	}

	current, err := managed.atlas.InspectSchema(ctx, "", &atlasSchema.InspectOptions{Tables: utils.Unique(names)})
	if err != nil {
		return nil, nil, err
	}

	plan, renamed := []atlasSchema.Change{}, []string{}
	for _, junction := range junctions {
		name := junction.entTable.Name
		table, ok := current.Table(name)
		if !ok {
			continue
		}

		if from, ok := oldNames[name]; ok && from != name {
			// The table of the relation is another one, which gets this name.
			if _, ok := current.Table(from); !ok {
				continue
			}
		} else if !refersToOtherTable(junction, table, newNames) {
			continue
		}

		newName, err := unusedTableName(ctx, managed.atlas, name)
		if err != nil {
			return nil, nil, err
		}
		plan = append(plan, setAsideTable(d.driver.Dialect(), table, newName)...)
		renamed = append(renamed, name)
		managed.warnf("table %s has the links of a removed relation and is renamed to %s", name, newName)
	}

	return plan, renamed, nil
}

// refersToOtherTable reports if a foreign key of the table refers to another table
// than the one of the junction.
func refersToOtherTable(junction *Model, table *atlasSchema.Table, newNames map[string]string) bool {
	for _, key := range junction.entTable.ForeignKeys {
		for _, existing := range table.ForeignKeys {
			if len(existing.Columns) != 1 || existing.Columns[0].Name != key.Columns[0].Name || existing.RefTable == nil {
				continue
			}

			target := existing.RefTable.Name
			if newName, ok := newNames[target]; ok {
				target = newName
			}
			// MySQL can store the names in lower case.
			if !strings.EqualFold(target, key.RefTable.Name) {
				return true
			}
		}
	}

	return false
}

func unusedTableName(ctx context.Context, atlasDriver atlasMigrate.Driver, name string) (string, error) {
	for i := 1; ; i++ {
		suffix := fmt.Sprintf("_old_%d", i)
		candidate := name[:min(len(name), maxTableNameLength-len(suffix))] + suffix
		found, err := atlasDriver.InspectSchema(ctx, "", &atlasSchema.InspectOptions{Tables: []string{candidate}})
		if err != nil {
			return "", err
		}
		if len(found.Tables) == 0 {
			return candidate, nil
		}
	}
}

// setAsideTable renames a table and drops what has a name that the new table needs:
// the names of indexes are unique in a schema of PostgreSQL and SQLite, those of
// foreign keys in a database of MySQL.
func setAsideTable(dialectName string, table *atlasSchema.Table, newName string) []atlasSchema.Change {
	changes := []atlasSchema.Change{}
	drop := func(change atlasSchema.Change) {
		changes = append(changes, &atlasSchema.ModifyTable{T: table, Changes: []atlasSchema.Change{change}})
	}
	if dialectName == dialect.MySQL {
		for _, key := range table.ForeignKeys {
			drop(&atlasSchema.DropForeignKey{F: key})
		}
	} else {
		for _, index := range table.Indexes {
			drop(&atlasSchema.DropIndex{I: index})
		}
	}

	return append(changes, &atlasSchema.RenameTable{From: table, To: cloneMigrateTableWithNewName(table, newName)})
}
