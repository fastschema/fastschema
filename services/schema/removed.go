package schemaservice

import (
	"maps"
	"slices"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
)

// removedColumns returns the columns that lose their field in a change.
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
		for _, column := range slices.Sorted(maps.Keys(before[table])) {
			renamed := slices.ContainsFunc(changes.RenameFields, func(c *db.RenameItem) bool {
				return c.From == column && c.SchemaNamespace == table
			})
			if after[now][column] == nil && !renamed && !isPrimary(before[table][column]) {
				removed = append(removed, &db.RenameItem{Type: "column", From: column, SchemaNamespace: table})
			}
		}
	}

	return removed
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
