package schemaservice

import (
	"maps"
	"slices"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/schema"
)

// CheckNames refuses new names of tables, columns and unique indexes that the database would
// cut, because the next migration would not find them. A name that the app already has does not
// prevent other changes.
func CheckNames(client db.Client, current, updated *schema.Builder, renameTables []*db.RenameItem) error {
	if client == nil {
		return nil
	}

	names := map[string]string{}
	for _, rename := range renameTables {
		names[rename.To] = rename.From
	}
	before, after := columnsOf(current), columnsOf(updated)
	for _, table := range slices.Sorted(maps.Keys(after)) {
		if before[table] == nil && entdbadapter.IsCut(client.Dialect(), table) {
			return errors.BadRequest("The name of the table '%s' is too long. PostgreSQL has a limit of 63 bytes", table)
		}

		columns := before[table]
		if from, ok := names[table]; ok {
			columns = before[from]
		}
		for _, column := range slices.Sorted(maps.Keys(after[table])) {
			if columns[column] == nil && entdbadapter.IsCut(client.Dialect(), column) {
				return errors.BadRequest(
					"The name of the column '%s' in the table '%s' is too long. PostgreSQL has a limit of 63 bytes", column, table,
				)
			}
		}
	}

	known := uniqueIndexes(current)
	for index, field := range uniqueIndexes(updated) {
		if known[index] == nil && entdbadapter.IsCut(client.Dialect(), index) {
			return errors.BadRequest(
				"The name of the index '%s' for the unique column '%s' is too long. PostgreSQL has a limit of 63 bytes", index, field.Name,
			)
		}
	}

	return nil
}

// uniqueIndexes returns the unique columns by the names that their indexes have on PostgreSQL.
func uniqueIndexes(builder *schema.Builder) map[string]*schema.Field {
	indexes := map[string]*schema.Field{}
	for _, s := range builder.Schemas() {
		for _, f := range s.Fields {
			if f.Unique && !f.Type.IsRelationType() && !isPrimary(f) {
				indexes[s.Namespace+"_"+f.Name+"_key"] = f
			}
		}
	}

	return indexes
}
