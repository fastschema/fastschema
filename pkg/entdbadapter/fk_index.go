package entdbadapter

import (
	"fmt"
	"hash/crc32"

	entSchema "entgo.io/ent/dialect/sql/schema"
)

// addForeignKeyIndexes adds an index for each foreign key that has none. Without it,
// loading the other side of a relation and deleting a record that others refer to
// read the whole table. MySQL creates these indexes itself.
func (d *Adapter) addForeignKeyIndexes() {
	if driver := goSqlDriverNameMap[d.config.Driver]; driver != "pgx" && driver != "sqlite3" {
		return
	}

	for _, table := range d.tables {
		for _, key := range table.ForeignKeys {
			column, ok := table.Column(key.Columns[0].Name)
			if !ok || len(key.Columns) != 1 || column.Unique || hasIndexOn(table, column) {
				continue
			}

			table.Indexes = append(table.Indexes, &entSchema.Index{
				Name:    foreignKeyIndexName(table.Name, column.Name),
				Columns: []*entSchema.Column{column},
			})
		}
	}
}

// hasIndexOn reports if the column is the first one of an index or the primary key.
func hasIndexOn(table *entSchema.Table, column *entSchema.Column) bool {
	if len(table.PrimaryKey) > 0 && table.PrimaryKey[0].Name == column.Name {
		return true
	}
	for _, index := range table.Indexes {
		if len(index.Columns) > 0 && index.Columns[0] != nil && index.Columns[0].Name == column.Name {
			return true
		}
	}

	return false
}

// foreignKeyIndexName includes the table, because the name is unique in the database.
// The hash distinguishes team.member_role_id from team_member.role_id, and names that
// PostgreSQL would cut.
func foreignKeyIndexName(table, column string) string {
	name := fmt.Sprintf("fk_%s_%s", table, column)
	suffix := fmt.Sprintf("_%08x", crc32.ChecksumIEEE([]byte(table+"\x00"+column)))

	return name[:min(len(name), maxTableNameLength-len(suffix))] + suffix
}
