package entdbadapter

import (
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entSql "entgo.io/ent/dialect/sql"
	entSchema "entgo.io/ent/dialect/sql/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The migration has the names that PostgreSQL stores everywhere, and the queries keep theirs.
func TestStoredNamesOfTheMigration(t *testing.T) {
	long := strings.Repeat("x", 63)
	key, column := &entSchema.Column{Name: long + "key"}, &entSchema.Column{Name: long + "column"}
	table := func(name string) *entSchema.Table {
		return &entSchema.Table{
			Name: name, Columns: []*entSchema.Column{key, column}, PrimaryKey: []*entSchema.Column{key},
			Indexes: []*entSchema.Index{{Name: "i", Columns: []*entSchema.Column{column, nil}}},
			ForeignKeys: []*entSchema.ForeignKey{{
				Columns: []*entSchema.Column{column}, RefColumns: []*entSchema.Column{key}, RefTable: &entSchema.Table{Name: long + "target"},
			}},
		}
	}
	adapter := func(dialectName string) *Adapter {
		return &Adapter{
			driver: entSql.OpenDB(dialectName, nil), tables: []*entSchema.Table{table(long + "table")},
			sharedJunctions: map[string][]*Model{"links": {{entTable: table(long + "table")}}},
		}
	}

	d := adapter(dialect.Postgres)
	require.ErrorContains(t, d.useStoredNames(), "are the same")
	key.Name = "key" + long
	for range 2 {
		require.NoError(t, d.useStoredNames())
		for _, table := range []*entSchema.Table{d.tables[0], d.sharedJunctions["links"][0].entTable} {
			assert.Equal(t, []string{long, long}, []string{table.Name, table.ForeignKeys[0].RefTable.Name})
			storedKey, storedColumn := table.Columns[0], table.Columns[1]
			assert.Equal(t, []string{("key" + long)[:63], long}, []string{storedKey.Name, storedColumn.Name})
			assert.Same(t, storedKey, table.PrimaryKey[0])
			assert.Same(t, storedColumn, table.Indexes[0].Columns[0])
			assert.Same(t, storedColumn, table.ForeignKeys[0].Columns[0])
			assert.Same(t, storedKey, table.ForeignKeys[0].RefColumns[0])
		}
	}
	assert.Equal(t, []string{"key" + long, long + "column"}, []string{key.Name, column.Name})

	d = adapter(dialect.SQLite)
	require.NoError(t, d.useStoredNames())
	assert.Equal(t, long+"table", d.tables[0].Name)
	assert.Same(t, column, d.tables[0].Columns[1])
}
