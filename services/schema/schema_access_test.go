package schemaservice_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The requests of these tests have no user, so none of them is from a root user.
func TestSchemaAccess(t *testing.T) {
	coded := func(table, fields string) string {
		return `{"name":"coded","namespace":"` + table + `","label_field":"name","fields":[` + fields + `]}`
	}
	const (
		name       = `{"type":"string","name":"name","label":"Name"}`
		secret     = `{"type":"string","name":"secret","label":"Secret","optional":true,"getter":"$undefined"}`
		noGetter   = `{"type":"string","name":"secret","label":"Secret","optional":true}`
		otherCase  = `{"type":"string","name":"Secret","label":"Secret","optional":true}`
		withColumn = `{"type":"relation","name":"category","label":"C","optional":true,"relation":{"schema":"category","field":"codeds","type":"o2m","optional":true,"source_column":"secret"}}`
	)
	schemas := map[string]string{"coded": coded("codeds", name+","+secret), "tag": testTagJSON}
	app, _, server := createSchemaService(t, &testSchemaSeviceConfig{extraSchemas: schemas})
	before := readDir(t, app.schemaDir)
	update := func(schema, more string) string { return `{"schema":` + schema + more + `}` }
	created := func(table, fields string) string {
		return `{"name":"new","namespace":"` + table + `","label_field":"name","fields":[` + fields + `]}`
	}

	for _, tt := range []struct{ name, method, path, body string }{
		{"new getter", "POST", "/schema", created("news", name+","+secret)},
		{"table of a schema", "POST", "/schema", created("categories", name)},
		{"table in another case", "POST", "/schema", created("Categories", name)},
		{"junction table", "POST", "/schema", created("roles_users", name)},
		{"table of the migrations", "POST", "/schema", created("fastschema_managed_objects", name)},
		{"change of the table", "PUT", "/schema/coded", update(coded("categories", name+","+secret), "")},
		{"rename of another table", "PUT", "/schema/coded",
			update(coded("codeds", name+","+secret), `,"rename_tables":[{"from":"categories","to":"codeds"}]`)},
		{"removed getter", "PUT", "/schema/coded", update(coded("codeds", name+","+noGetter), "")},
		{"removed field", "PUT", "/schema/coded", update(coded("codeds", name), "")},
		{"field in another case", "PUT", "/schema/coded", update(coded("codeds", name+","+secret+","+otherCase), "")},
		{"renamed field", "PUT", "/schema/coded",
			update(coded("codeds", name+","+secret), `,"rename_fields":[{"from":"secret","to":"open"}]`)},
		{"column of a relation", "PUT", "/schema/coded", update(coded("codeds", name+","+secret+","+withColumn), "")},
		{"deleted schema", "DELETE", "/schema/coded", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status, body := send(t, server, tt.method, tt.path, tt.body)
			assert.Equal(t, 403, status, body)
			assert.Equal(t, before, readDir(t, app.schemaDir))
		})
	}

	for _, tt := range []struct{ name, method, path, body string }{
		{"unchanged getter", "PUT", "/schema/coded", update(coded("codeds", name+","+secret), "")},
		{"free table", "POST", "/schema", created("news", name)},
		{"without getters", "DELETE", "/schema/new", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status, body := send(t, server, tt.method, tt.path, tt.body)
			assert.Equal(t, 200, status, body)
		})
	}
}
