package schemaservice

import (
	"maps"
	"slices"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
)

// removedColumns returns the columns that lose their field in a change, and the ones without a
// field whose name another column gets.
func removedColumns(current, updated *schema.Builder, changes *db.Changes) []*db.RenameItem {
	removed := []*db.RenameItem{}
	before, after := columnsOf(current), columnsOf(updated)
	for _, table := range slices.Sorted(maps.Keys(before)) {
		now := table
		if rename := utils.Find(changes.RenameTables, func(c *db.RenameItem) bool { return c.From == table }); rename != nil {
			now = rename.To
		}
		if after[now] == nil {
			continue // Nothing is written to the table of a removed schema.
		}
		renames := utils.Filter(changes.RenameFields, func(c *db.RenameItem) bool { return c.SchemaNamespace == table })
		names := slices.Collect(maps.Keys(before[table]))
		for _, rename := range renames {
			names = append(names, rename.To)
		}
		slices.Sort(names)
		for _, column := range slices.Compact(names) {
			field := before[table][column]
			if field != nil && isPrimary(field) || slices.ContainsFunc(renames, func(c *db.RenameItem) bool { return c.From == column }) {
				continue
			}
			if field != nil && after[now][column] == nil || isTaken(column, renames, before[table], after[now]) {
				removed = append(removed, &db.RenameItem{Type: "column", From: column, SchemaNamespace: table})
			}
		}
	}

	return removed
}

// isTaken reports whether a rename gives the name of the column to another one. If the first
// column of the renames has no field anymore, the request is sent again after a success. The
// same is possible if both have a field before and after the change.
func isTaken(column string, renames []*db.RenameItem, before, after map[string]*schema.Field) bool {
	first := column
	for range renames {
		if rename := utils.Find(renames, func(c *db.RenameItem) bool { return c.To == first }); rename != nil {
			first = rename.From
		}
	}
	if first == column || before[first] == nil || after[column] == nil {
		return false
	}

	return before[column] == nil || after[first] == nil && !before[column].IsSystemField
}

func isPrimary(f *schema.Field) bool { return f.DB != nil && f.DB.Key == schema.DBPrimaryKey }

// columnsOf returns the fields of all tables by their columns.
func columnsOf(builder *schema.Builder) map[string]map[string]*schema.Field {
	tables := map[string]map[string]*schema.Field{}
	for _, s := range builder.Schemas() {
		if tables[s.Namespace] == nil {
			tables[s.Namespace] = map[string]*schema.Field{}
		}
		for _, f := range s.Fields {
			if !f.Type.IsRelationType() {
				tables[s.Namespace][f.Name] = f
			} else if f.Relation != nil && f.Relation.HasFKs() {
				tables[s.Namespace][f.Relation.SourceColumn] = f
			}
		}
	}

	return tables
}
