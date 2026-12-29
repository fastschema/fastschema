package validation

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newUUIDBuilder(t *testing.T) *schema.Builder {
	t.Helper()
	dir := t.TempDir()
	for name, fields := range map[string]string{
		"team": `{"type": "relation", "name": "members", "label": "Members", "optional": true, "relation": {"schema": "member", "field": "team", "type": "o2m", "owner": true}},
			{"type": "relation", "name": "tags", "label": "Tags", "optional": true, "relation": {"schema": "member", "field": "teams", "type": "m2m", "owner": true}}`,
		"member": `{"type": "relation", "name": "team", "label": "Team", "optional": true, "relation": {"schema": "team", "field": "members", "type": "o2m"}},
			{"type": "relation", "name": "teams", "label": "Teams", "optional": true, "relation": {"schema": "team", "field": "tags", "type": "m2m"}}`,
	} {
		content := fmt.Sprintf(`{"name": "%[1]s", "namespace": "%[1]ss", "label_field": "title", "fields": [
			{"type": "uuid", "name": "id", "label": "ID", "db": {"key": "PRI"}}, {"type": "string", "name": "title", "label": "Title"},
			{"type": "json", "name": "meta", "label": "Meta", "optional": true}, %[2]s]}`, name, fields)
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".json"), []byte(content), 0o600))
	}
	return u.Must(schema.NewBuilderFromDir(dir))
}

func TestUUIDKeys(t *testing.T) {
	clients := []h.DBClient{h.NewSQLiteClient(t, "sqlite", filepath.Join(t.TempDir(), "test.db"), migrations(t), newUUIDBuilder(t))}
	for _, config := range h.MysqlConfigs {
		clients = append(clients, h.NewMySQLClient(t, config, newUUIDBuilder(t), migrations(t)))
	}
	for _, config := range h.PostgresConfigs {
		clients = append(clients, h.NewPostgresClient(t, config, newUUIDBuilder(t), migrations(t)))
	}

	for _, client := range clients {
		t.Run(client.Name, func(t *testing.T) { testUUIDKeys(t, client.C) })
	}
}

func testUUIDKeys(t *testing.T, client db.Client) {
	teams, members := u.Must(client.Model("team")), u.Must(client.Model("member"))
	record := func(id any) *entity.Entity { return entity.New().Set("id", id) }
	create := func(model db.Model, field string, value any) (any, error) {
		return model.Create(h.Ctx(), entity.New().Set("title", "a").Set("meta", map[string]any{"a": 1}).Set(field, value))
	}
	team := u.Must(create(teams, "id", sampleUUID))
	u.Must(create(members, "team", record(sampleUUID)))
	member := u.Must(create(members, "team", nil))
	_, err := create(teams, "members", []*entity.Entity{record(member)})
	require.NoError(t, err)

	// PostgreSQL and MariaDB check the text of a key on their own.
	if client.Dialect() == dialect.SQLite {
		for _, id := range []any{"abc", 5, true} {
			_, err := create(teams, "id", id)
			assertRefused(t, err, "id", id)
		}
	}
	for _, id := range []any{"abc", 5} {
		_, err := create(members, "team", record(id))
		assertRefused(t, err, "team", id)
		for _, field := range []string{"members", "tags"} {
			_, err := create(teams, field, []*entity.Entity{record(id)})
			assertRefused(t, err, field, id)
			for _, operator := range []string{"$add", "$clear"} {
				_, err := teams.Mutation().Where(db.EQ("id", team)).
					Update(h.Ctx(), entity.New().Set(operator, entity.New().Set(field, []*entity.Entity{record(id)})))
				assertRefused(t, err, field, operator, id)
			}
		}
	}
	assert.Equal(t, 2, u.Must(teams.Query().Count(h.Ctx())))
	assert.Equal(t, 2, u.Must(members.Query().Count(h.Ctx())))
}
