package validation

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each rule accepts only the value that the databases store for the default.
var defaults = []struct {
	fieldType, value, rules string
	stored                  any
}{
	{"string", `"it's"`, `{"pattern": "^it's$"}`, "it's"},
	{"string", `5`, `{"pattern": "^5$"}`, "5"},
	{"string", `-5.5`, `{"pattern": "^-5[.]5$"}`, "-5.5"},
	{"int", `5`, `{"min": 5, "max": 5}`, 5},
	{"int", `"5"`, `{"min": 5, "max": 5}`, 5},
	{"int", `" 5 "`, `{"min": 5, "max": 5}`, 5},
	{"int64", `1000000`, `{"min": 1000000, "max": 1000000}`, int64(1000000)},
	{"int64", `"9007199254740993"`, `{"min": 9007199254740993, "max": 9007199254740993}`, int64(9007199254740993)},
	{"float64", `0.8`, `{"min": 0.8, "max": 0.8}`, 0.8},
	{"float64", `".5"`, `{"min": 0.5, "max": 0.5}`, 0.5},
	{"float32", `0.3`, `{"min": 0.3, "max": 0.3}`, float32(0.3)},
	{"int", `7`, `{"min": 7, "max": 7}`, 7},
}

func newDefaultBuilder(t *testing.T) *schema.Builder {
	t.Helper()
	fields := `{"type": "string", "name": "title", "label": "Title"}`
	for i, field := range defaults {
		fields += fmt.Sprintf(`, {"type": "%s", "name": "f%d", "label": "F", "optional": %t, "default": %s, "validation": %s}`,
			field.fieldType, i, i%2 == 0, field.value, field.rules)
	}
	dir := t.TempDir()
	content := `{"name": "item", "namespace": "items", "label_field": "title", "fields": [` + fields + `]}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "item.json"), []byte(content), 0o600))
	return u.Must(schema.NewBuilderFromDir(dir))
}

func TestDefaultsFollowTheRules(t *testing.T) {
	file := filepath.Join(t.TempDir(), "test.db")
	clients := []h.DBClient{h.NewSQLiteClient(t, "sqlite", file, migrations(t), newDefaultBuilder(t))}
	for _, config := range h.MysqlConfigs {
		clients = append(clients, h.NewMySQLClient(t, config, newDefaultBuilder(t), migrations(t)))
	}
	for _, config := range h.PostgresConfigs {
		clients = append(clients, h.NewPostgresClient(t, config, newDefaultBuilder(t), migrations(t)))
	}

	for _, client := range clients {
		t.Run(client.Name, func(t *testing.T) {
			model := u.Must(client.C.Model("item"))
			id := u.Must(model.Create(h.Ctx(), entity.New().Set("title", "defaults")))
			record := u.Must(model.Query(db.EQ("id", id)).First(h.Ctx()))
			for i, field := range defaults {
				stored := record.Get(fmt.Sprintf("f%d", i))
				assert.EqualValues(t, field.stored, stored, "%s %s", field.fieldType, field.value)
				assert.Empty(t, model.Schema().Field(fmt.Sprintf("f%d", i)).CheckValue(stored), "%v", stored)
			}
		})
	}
}
