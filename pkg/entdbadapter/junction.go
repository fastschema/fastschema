package entdbadapter

import (
	"context"
	"fmt"
	"slices"
	"strings"

	atlasMigrate "ariga.io/atlas/sql/migrate"
	atlasSchema "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	entSchema "entgo.io/ent/dialect/sql/schema"
	"github.com/fastschema/fastschema/db"
)

// maxNameLength is the limit of PostgreSQL, which cuts longer names.
const maxNameLength = 63

// planJunctions returns the changes that rename the junction tables of removed
// relations, if they are part of the changes or if a new relation needs their name.
// A relation that is removed in another way, like in the files of the schemas, keeps
// its table, but its links have no meaning for a relation with another schema, and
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
	names = append(names, changes.RemovedJunctions...)
	if len(names) == 0 {
		return nil, nil, nil
	}

	current, err := inspectTables(ctx, managed.atlas, names)
	if err != nil {
		return nil, nil, err
	}

	plan, renamed, kept := []atlasSchema.Change{}, []string{}, map[*Model]*atlasSchema.Table{}
	used := map[string]bool{}
	setAside := func(name string, table *atlasSchema.Table) error {
		newName, err := unusedTableName(ctx, managed.atlas, name, used)
		if err != nil {
			return err
		}
		plan = append(plan, setAsideTable(d.driver.Dialect(), table, newName)...)
		renamed = append(renamed, name)
		managed.warnf("table %s has the links of a removed relation and is renamed to %s", name, newName)
		return nil
	}

	for _, name := range changes.RemovedJunctions {
		if table, ok := managed.currentTable(current, name); ok {
			if err := setAside(name, table); err != nil {
				return nil, nil, err
			}
		}
	}

	for _, junction := range junctions {
		name := junction.entTable.Name
		table, ok := managed.currentTable(current, name)
		if !ok || slices.Contains(renamed, name) {
			continue
		}

		if from, ok := oldNames[name]; ok && from != name {
			// The table of the relation is another one, which gets this name.
			if _, ok := current.Table(from); !ok {
				continue
			}
		} else if !refersToOtherTable(junction, table, newNames) || d.useSharedJunction(junction, table, newNames) {
			kept[junction] = table
			continue
		}

		if err := setAside(name, table); err != nil {
			return nil, nil, err
		}
	}

	d.nameJunctionIndexes(junctions, kept)

	return plan, renamed, nil
}

// useSharedJunction reports if the table belongs to another relation that has the
// same junction table. New relations cannot share one, but in an app that has such
// relations, the one that has the table keeps it.
func (d *Adapter) useSharedJunction(junction *Model, table *atlasSchema.Table, newNames map[string]string) bool {
	for _, shared := range d.sharedJunctions[junction.name] {
		if !refersToOtherTable(shared, table, newNames) {
			junction.entTable.ForeignKeys = shared.entTable.ForeignKeys
			return true
		}
	}

	return false
}

// nameJunctionIndexes sets the names of the unique indexes. Existing tables keep the
// name they have. By default, it is made from the names of the columns, but the name
// is unique in a schema of PostgreSQL and SQLite, and tables with a configured name
// can have the same columns as another one.
func (d *Adapter) nameJunctionIndexes(junctions []*Model, kept map[*Model]*atlasSchema.Table) {
	used := map[string]bool{}
	for _, table := range kept {
		for _, index := range table.Indexes {
			used[index.Name] = true
		}
	}

	for _, junction := range junctions {
		index := junctionIndex(junction)
		if index == nil {
			continue
		}

		if table, ok := kept[junction]; ok {
			for _, existing := range table.Indexes {
				if hasColumns(existing, index.Columns) {
					index.Name = existing.Name
				}
			}
			continue
		}

		for i, name := 1, index.Name; used[index.Name] && d.driver.Dialect() != dialect.MySQL; i++ {
			index.Name = shortName(name, fmt.Sprintf("_%d", i))
		}
		used[index.Name] = true
	}
}

// junctionIndex returns the unique index of the foreign keys.
func junctionIndex(junction *Model) *entSchema.Index {
	for _, index := range junction.entTable.Indexes {
		if index.Unique && index.Name == defaultJunctionIndexName(junction.entTable.Columns) {
			return index
		}
	}
	return nil
}

func defaultJunctionIndexName(columns []*entSchema.Column) string {
	return fmt.Sprintf("unique_%s_%s", min(columns[0].Name, columns[1].Name), max(columns[0].Name, columns[1].Name))
}

func hasColumns(index *atlasSchema.Index, columns []*entSchema.Column) bool {
	if !index.Unique || len(index.Parts) != len(columns) {
		return false
	}
	for i, part := range index.Parts {
		if part.C == nil || part.C.Name != columns[i].Name {
			return false
		}
	}
	return true
}

// shortName cuts the name if it is too long with the suffix.
func shortName(name, suffix string) string {
	if longest := maxNameLength - len(suffix); len(name) > longest {
		name = strings.ToValidUTF8(name[:longest], "") // without a part of a letter
	}

	return name + suffix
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

// unusedTableName adds the name to the used ones, which the migration will create.
func unusedTableName(ctx context.Context, atlasDriver atlasMigrate.Driver, name string, used map[string]bool) (string, error) {
	var err error
	unused := unusedName(name, "_old_", func(candidate string) bool {
		if used[candidate] {
			return true
		}
		var found *atlasSchema.Schema
		found, err = atlasDriver.InspectSchema(ctx, "", &atlasSchema.InspectOptions{Tables: []string{candidate}})
		return err == nil && len(found.Tables) > 0
	})
	used[unused] = true

	return unused, err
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
