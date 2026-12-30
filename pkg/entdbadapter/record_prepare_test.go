package entdbadapter

import (
	"context"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// PostgreSQL changes a record that matches only since the others were locked. Nobody has seen
// it before the change, so the statement must be undone.
func TestMoreRecordsThanLocked(t *testing.T) {
	recorded := false
	prepared := &preparedMutation{locked: 1, records: []func(context.Context) error{func(context.Context) error {
		recorded = true
		return nil
	}}}
	require.ErrorContains(t, prepared.finish(t.Context(), 2), "at the same time")
	assert.False(t, recorded)
	require.NoError(t, prepared.finish(t.Context(), 1))
	assert.True(t, recorded)
}

// The names of the collations of MySQL are unknown to the other databases.
func TestCollationOfMySQL(t *testing.T) {
	s := &schema.Schema{Name: "word", Namespace: "words", Fields: []*schema.Field{
		{Type: schema.TypeString, Name: "binary", DB: &schema.FieldDB{Collation: "utf8mb4_bin"}},
		{Type: schema.TypeString, Name: "own", DB: &schema.FieldDB{Collation: "C"}},
	}}
	for name, expected := range map[string][]string{
		dialect.MySQL: {"utf8mb4_bin", "C"}, dialect.Postgres: {"", "C"}, dialect.SQLite: {"", "C"},
	} {
		assert.Equal(t, expected[0], columnCollation(name, s.Fields[0]))
		assert.Equal(t, expected[1], columnCollation(name, s.Fields[1]))
	}
}
