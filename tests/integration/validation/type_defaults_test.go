package validation

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type typeDefault struct {
	fieldType, value string // the value is JSON
	want             any
}

// typeDefaults has the defaults that a database would store, but the app could not read,
// and the ones that it can read.
func typeDefaults(dialectName string) (refused, accepted []typeDefault) {
	accepted = []typeDefault{
		{"bool", `true`, true}, {"bool", `false`, false}, {"int", `5`, 5}, {"int", `"5"`, 5}, {"int", `1e3`, 1000},
		{"float64", `1.5`, 1.5}, {"float64", `"1.5"`, 1.5}, {"float64", `1e300`, 1e300}, {"string", `5`, "5"}, {"string", `"abc"`, "abc"},
	}
	switch dialectName {
	case dialect.SQLite:
		refused = []typeDefault{
			{"bool", `5`, nil}, {"bool", `0.5`, nil}, {"bool", `"yes"`, nil}, {"bool", `""`, nil},
			{"int", `1.5`, nil}, {"int", `"1.5"`, nil}, {"int", `"abc"`, nil}, {"int", `""`, nil}, {"int", `1e20`, nil},
			{"float64", `"abc"`, nil}, {"float64", `"Infinity"`, nil}, {"float64", `"NaN"`, nil}, {"float64", `"1e400"`, nil},
			{"float32", `1e300`, nil}, {"float32", `"1e300"`, nil}, {"json", `"abc"`, nil}, {"json", `"{bad"`, nil},
			{"time", `5`, nil}, {"time", `"5"`, nil}, {"time", `true`, nil}, {"time", `"2026-01-02"`, nil},
			{"uuid", `5`, nil}, {"uuid", `true`, nil},
		}
		accepted = append(accepted, []typeDefault{
			{"bool", `1`, true}, {"bool", `0`, false}, {"bool", `"true"`, true}, {"bool", `"1"`, true}, {"int", `true`, 1}, {"float64", `true`, 1.0},
			{"json", `"{\"a\": 1}"`, map[string]any{"a": 1.0}}, {"json", `""`, nil},
			{"time", `1767323045`, time.Unix(1767323045, 0).UTC()}, {"time", `"'2026-01-02 03:04:05'"`, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
			{"uuid", `"'` + sampleUUID + `'"`, uuid.MustParse(sampleUUID)},
		}...)
	case dialect.MySQL:
		refused = []typeDefault{{"bool", `5`, nil}, {"bool", `-1`, nil}, {"float32", `1e300`, nil}, {"uuid", `"abc"`, nil}, {"uuid", `5`, nil}, {"uuid", `"uuid()"`, nil}}
		accepted = append(accepted, []typeDefault{
			{"bool", `1`, true}, {"int", `1.5`, 2}, {"int", `"1.5"`, 2}, {"uuid", `"` + sampleUUID + `"`, uuid.MustParse(sampleUUID)},
			{"time", `"2026-01-02 03:04:05"`, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
		}...)
	case dialect.Postgres:
		refused = []typeDefault{{"float64", `"Infinity"`, nil}, {"float64", `"NaN"`, nil}, {"time", `"'infinity'"`, nil}}
		accepted = append(accepted, []typeDefault{
			{"bool", `"yes"`, true}, {"int", `1.5`, 2}, {"uuid", `"'` + sampleUUID + `'"`, uuid.MustParse(sampleUUID)},
		}...)
	}

	return refused, accepted
}

func typeDefaultsBuilder(t *testing.T, dialectName string) *schema.Builder {
	t.Helper()
	_, accepted := typeDefaults(dialectName)
	fields := `{"type": "string", "name": "title", "label": "Title"}`
	for i, value := range accepted {
		fields += fmt.Sprintf(`, {"type": "%s", "name": "f%d", "label": "F", "optional": true, "default": %s}`, value.fieldType, i, value.value)
	}
	dir := t.TempDir()
	content := `{"name": "item", "namespace": "items", "label_field": "title", "fields": [` + fields + `]}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "item.json"), []byte(content), 0o600))
	return u.Must(schema.NewBuilderFromDir(dir))
}

func TestInvalidDefaults(t *testing.T) {
	for _, dialectName := range []string{dialect.SQLite, dialect.MySQL, dialect.Postgres} {
		refused, _ := typeDefaults(dialectName)
		expression := &schema.Schema{Fields: []*schema.Field{{Name: "f", Type: schema.TypeUUID, Default: "(uuid())"}}}
		assert.Empty(t, entdbadapter.InvalidDefaults(dialectName, expression))
		for _, value := range refused {
			s := &schema.Schema{Name: "item", Fields: []*schema.Field{{Name: "f", Type: schema.FieldTypeFromString(value.fieldType)}}}
			require.NoError(t, json.Unmarshal([]byte(value.value), &s.Fields[0].Default))
			errs := entdbadapter.InvalidDefaults(dialectName, s)
			if assert.Len(t, errs, 1, "%s: %s %s", dialectName, value.fieldType, value.value) {
				assert.Equal(t, "f", errs[0].Field)
				assert.Equal(t, "field.default_invalid", errs[0].Code)
			}
		}
	}
}

func TestDefaultsOfTypes(t *testing.T) {
	file := filepath.Join(t.TempDir(), "test.db")
	clients := []h.DBClient{h.NewSQLiteClient(t, "sqlite", file, migrations(t), typeDefaultsBuilder(t, dialect.SQLite))}
	for _, config := range h.MysqlConfigs {
		clients = append(clients, h.NewMySQLClient(t, config, typeDefaultsBuilder(t, dialect.MySQL), migrations(t)))
	}
	for _, config := range h.PostgresConfigs {
		clients = append(clients, h.NewPostgresClient(t, config, typeDefaultsBuilder(t, dialect.Postgres), migrations(t)))
	}

	for _, client := range clients {
		t.Run(client.Name, func(t *testing.T) {
			model := u.Must(client.C.Model("item"))
			assert.Empty(t, entdbadapter.InvalidDefaults(client.C.Dialect(), model.Schema()))
			id := u.Must(model.Create(h.Ctx(), entity.New().Set("title", "defaults")))
			record := u.Must(model.Query(db.EQ("id", id)).First(h.Ctx()))
			_, accepted := typeDefaults(client.C.Dialect())
			for i, value := range accepted {
				stored := record.Get(fmt.Sprintf("f%d", i))
				if at, isTime := stored.(time.Time); isTime {
					stored = at.UTC()
				}
				assert.EqualValues(t, value.want, stored, "%s %s", value.fieldType, value.value)
			}
		})
	}
}
