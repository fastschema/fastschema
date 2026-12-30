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
		names, former := slices.Collect(maps.Keys(before[table])), map[string]string{}
		for _, rename := range renames {
			names = append(names, rename.To)
			former[rename.To] = rename.From
		}
		slices.Sort(names)
		for _, column := range slices.Compact(names) {
			field := before[table][column]
			if field != nil && isPrimary(field) || slices.ContainsFunc(renames, func(c *db.RenameItem) bool { return c.From == column }) {
				continue
			}
			if field != nil && after[now][column] == nil || schema.TakesName(column, former, fieldIn(before[table]), fieldIn(after[now])) {
				removed = append(removed, &db.RenameItem{Type: "column", From: column, SchemaNamespace: table})
			}
		}
	}

	return removed
}

func fieldIn(fields map[string]*schema.Field) func(name string) *schema.Field {
	return func(name string) *schema.Field { return fields[name] }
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
