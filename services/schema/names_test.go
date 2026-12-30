package schemaservice

import (
	"fmt"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type clientOf struct {
	db.Client

	dialect string
}

func (c clientOf) Dialect() string { return c.dialect }

func TestCheckNames(t *testing.T) {
	long, longer := strings.Repeat("a", 64), strings.Repeat("b", 65)
	builder := func(table string, fields ...string) *schema.Builder {
		items := []string{`{"type":"string","name":"title","label":"T"}`}
		for _, name := range fields {
			name, unique := strings.CutSuffix(name, " unique")
			items = append(items, fmt.Sprintf(`{"type":"string","name":"%s","label":"F","optional":true,"unique":%t}`, name, unique))
		}
		s, err := schema.NewSchemaFromJSON(fmt.Sprintf(
			`{"name":"note","namespace":"%s","label_field":"title","fields":[%s]}`, table, strings.Join(items, ","),
		))
		require.NoError(t, err)
		b, err := schema.NewBuilderFromSchemas("", map[string]*schema.Schema{"note": s})
		require.NoError(t, err)
		return b
	}
	rename := func(from, to string) []*db.RenameItem { return []*db.RenameItem{{From: from, To: to}} }

	for name, tt := range map[string]struct {
		current, updated *schema.Builder
		renameTables     []*db.RenameItem
		want             string
	}{
		"63 bytes":               {builder("notes"), builder("notes", long[1:]), nil, ""},
		"64 bytes":               {builder("notes"), builder("notes", long), nil, "column '" + long},
		"letters of three bytes": {builder("notes"), builder("notes", strings.Repeat("\u1ed3", 22)), nil, "column"},
		"known field":            {builder("notes", long), builder("notes", long, "more"), nil, ""},
		"field to a shorter one": {builder("notes", long), builder("notes", "short"), nil, ""},
		"field to another one":   {builder("notes", long), builder("notes", longer), nil, "column '" + longer},
		"known table":            {builder(long), builder(long, "more"), nil, ""},
		"new table":              {builder("notes"), builder(long), rename("notes", long), "table '" + long},
		"table to a shorter one": {builder(long, longer), builder("notes", longer), rename(long, "notes"), ""},
		"longest unique field":   {builder("notes"), builder("notes", long[:53]+" unique"), nil, ""},
		"longer unique field":    {builder("notes"), builder("notes", long[:54]+" unique"), nil, "index 'notes_" + long[:54]},
		"field becomes unique":   {builder("notes", long[:54]), builder("notes", long[:54]+" unique"), nil, "index"},
		"known unique field":     {builder("notes", long[:54]+" unique"), builder("notes", long[:54]+" unique", "more"), nil, ""},
		"table of a unique field": {builder("notes", long[:53]+" unique"), builder("others", long[:53]+" unique"),
			rename("notes", "others"), "index 'others_"},
		"another table": {builder("notes", long), builder("others", long), nil, "column '" + long},
	} {
		t.Run(name, func(t *testing.T) {
			err := CheckNames(clientOf{dialect: dialect.Postgres}, tt.current, tt.updated, tt.renameTables)
			if tt.want == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tt.want)
			}
			assert.NoError(t, CheckNames(clientOf{dialect: dialect.MySQL}, tt.current, tt.updated, tt.renameTables))
		})
	}
	assert.NoError(t, CheckNames(nil, nil, nil, nil))
}
