package managed

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJunctionSQLite(t *testing.T) {
	testJunctions(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
		return h.NewSQLiteClient(t, "sqlite", filepath.Join(t.TempDir(), "junction.db"), migrationDir, sb)
	})
}

func TestJunctionMySQL(t *testing.T) {
	for _, cfg := range h.MysqlConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testJunctions(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewMySQLClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

func TestJunctionPostgres(t *testing.T) {
	for _, cfg := range h.PostgresConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testJunctions(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewPostgresClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

// docBuilder has docs with a many-to-many relation to the target. The IDs of
// robots are numbers, those of the others are UUIDs.
func docBuilder(t *testing.T, field, target string) *schema.Builder {
	t.Helper()
	dir := t.TempDir()
	relation := func(name, target, field string, owner bool) string {
		return fmt.Sprintf(`, {"type": "relation", "name": %q, "label": "Relation", "optional": true,
			"relation": {"schema": %q, "field": %q, "type": "m2m", "owner": %t}}`, name, target, field, owner)
	}
	for _, name := range []string{"doc", "person", "company", "robot"} {
		fields := `{"type": "string", "name": "name", "label": "Name", "sortable": true}`
		if name == "robot" {
			fields = `{"type": "uint64", "name": "id", "label": "ID", "db": {"key": "PRI", "increment": true}}, ` + fields
		}
		if name == "doc" && target != "" {
			fields += relation(field, target, "docs", false)
		}
		if name == target {
			fields += relation("docs", "doc", field, true)
		}
		content := fmt.Sprintf(`{"name": %q, "namespace": %q, "label_field": "name", "fields": [%s]}`, name, name+"_items", fields)
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".json"), []byte(content), 0o600))
	}
	return u.Must(schema.NewBuilderFromDir(dir))
}

func testJunctions(t *testing.T, create createClient) {
	client := create(t, docBuilder(t, "owners", "person"), t.TempDir()).C
	reloadDocs := func(field, target string, changes *db.Changes) {
		t.Helper()
		reloaded, err := client.Reload(ctx, docBuilder(t, field, target), changes, false)
		require.NoError(t, err)
		t.Cleanup(func() { _ = reloaded.Close() })
		client = reloaded
	}
	link := func(target, name string) {
		t.Helper()
		doc, err := u.Must(client.Model("doc")).Create(ctx, entity.New().Set("name", "doc of "+name))
		require.NoError(t, err)
		_, err = u.Must(client.Model(target)).CreateFromJSON(ctx, fmt.Sprintf(`{"name": %q, "docs": [{"id": "%v"}]}`, name, doc))
		require.NoError(t, err)
	}
	linked := func(field string) []string {
		t.Helper()
		docs, err := u.Must(client.Model("doc")).Query().Select("name", field).Order("name").Get(ctx)
		require.NoError(t, err)
		names := []string{}
		for _, doc := range docs {
			for _, target := range doc.Get(field).([]*entity.Entity) {
				names = append(names, target.GetString("name"))
			}
		}
		return names
	}
	links := func(table string) int {
		t.Helper()
		rows, err := client.Query(ctx, "SELECT * FROM "+table)
		require.NoError(t, err)
		return len(rows)
	}

	link("person", "Ann")
	reloadDocs("", "", nil)
	assert.Equal(t, 1, links("docs_owners"), "removing a relation keeps the links")

	reloadDocs("owners", "person", nil)
	assert.Equal(t, []string{"Ann"}, linked("owners"), "the same relation has its links again")

	// Other IDs of the same type are not links to the new schema either.
	reloadDocs("", "", nil)
	reloadDocs("owners", "company", nil)
	assert.Empty(t, linked("owners"))
	assert.Equal(t, 1, links("docs_owners_old_1"))
	link("company", "Acme")
	assert.Equal(t, []string{"Acme"}, linked("owners"))

	// The IDs have another type, and the target changes at once.
	reloadDocs("owners", "robot", nil)
	assert.Empty(t, linked("owners"))
	assert.Equal(t, 1, links("docs_owners_old_1"))
	assert.Equal(t, 1, links("docs_owners_old_2"))
	link("robot", "R2")
	assert.Equal(t, []string{"R2"}, linked("owners"))

	// A renamed relation keeps its links, also if a removed one had the name.
	reloadDocs("", "", nil)
	reloadDocs("keepers", "robot", nil)
	link("robot", "C3")
	reloadDocs("owners", "robot", &db.Changes{
		RenameFields: []*db.RenameItem{{
			Type: "column", From: "keepers", To: "owners", SchemaName: "docs_keepers", SchemaNamespace: "docs_keepers",
		}},
		RenameTables: []*db.RenameItem{{Type: "table", From: "docs_keepers", To: "docs_owners", IsJunctionTable: true}},
	})
	assert.Equal(t, []string{"C3"}, linked("owners"))
	assert.Equal(t, 1, links("docs_owners_old_3"))

	// Nothing is left to do for the next start.
	reloadDocs("owners", "robot", nil)
	assert.Equal(t, []string{"C3"}, linked("owners"))

	// The files of manual migrations do the same.
	dir := t.TempDir()
	config := client.Config().Clone()
	config.MigrationMode, config.MigrationDir = "manual", dir
	manual, err := entdbadapter.NewEntClient(config, docBuilder(t, "owners", "person"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = manual.Close() })
	require.NoError(t, manual.GenerateMigrationFiles(ctx, "person"))
	assert.Equal(t, 1, links("docs_owners"), "nothing is applied")
	migrate := func(pattern string) {
		t.Helper()
		files := u.Must(filepath.Glob(filepath.Join(dir, pattern)))
		require.Len(t, files, 1)
		for _, statement := range strings.Split(string(u.Must(os.ReadFile(files[0]))), ";\n") {
			if strings.TrimSpace(statement) != "" {
				_, err := manual.DB().ExecContext(ctx, statement)
				require.NoError(t, err, statement)
			}
		}
	}
	migrate("*.up.sql")
	client = manual
	assert.Empty(t, linked("owners"))
	assert.Equal(t, 1, links("docs_owners_old_4"))
	link("person", "Bob")
	assert.Equal(t, []string{"Bob"}, linked("owners"))
	require.NoError(t, manual.GenerateMigrationFiles(ctx, "nothing"))
	assert.Len(t, u.Must(filepath.Glob(filepath.Join(dir, "*.up.sql"))), 1)

	migrate("*.down.sql")
	client, err = entdbadapter.NewEntClient(config, docBuilder(t, "owners", "robot"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	assert.Equal(t, []string{"C3"}, linked("owners"))
}

func TestForeignKeyIndexesSQLite(t *testing.T) {
	testForeignKeyIndexes(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
		return h.NewSQLiteClient(t, "sqlite", filepath.Join(t.TempDir(), "indexes.db"), migrationDir, sb)
	})
}

func TestForeignKeyIndexesMySQL(t *testing.T) {
	for _, cfg := range h.MysqlConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testForeignKeyIndexes(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewMySQLClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

func TestForeignKeyIndexesPostgres(t *testing.T) {
	for _, cfg := range h.PostgresConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testForeignKeyIndexes(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewPostgresClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

// Every foreign key has exactly one index that starts with its column.
func testForeignKeyIndexes(t *testing.T, create createClient) {
	count := func(client db.Client, name, column string) int {
		found := 0
		for _, index := range table(t, client, name).Indexes {
			if index.Parts[0].C != nil && index.Parts[0].C.Name == column {
				found++
			}
		}
		return found
	}
	t.Run("many to many", func(t *testing.T) {
		client := create(t, docBuilder(t, "owners", "person"), t.TempDir()).C
		defer client.Close()
		assert.Equal(t, 1, count(client, "docs_owners", "docs"))
		assert.Equal(t, 1, count(client, "docs_owners", "owners"))
	})

	client := create(t, item{}.builder(t), t.TempDir()).C
	assert.Equal(t, 1, count(client, "items", "owner_id"))

	// A restart changes nothing.
	dir := t.TempDir()
	config := client.Config().Clone()
	config.MigrationDir = dir
	restarted, err := entdbadapter.NewEntClient(config, item{}.builder(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = restarted.Close() })
	assert.Equal(t, 1, count(restarted, "items", "owner_id"))
	assert.Empty(t, u.Must(os.ReadDir(dir)))
}

func TestSharedJunctionSQLite(t *testing.T) {
	testSharedJunction(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
		return h.NewSQLiteClient(t, "sqlite", filepath.Join(t.TempDir(), "shared.db"), migrationDir, sb)
	})
}

func TestSharedJunctionMySQL(t *testing.T) {
	for _, cfg := range h.MysqlConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testSharedJunction(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewMySQLClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

func TestSharedJunctionPostgres(t *testing.T) {
	for _, cfg := range h.PostgresConfigs {
		t.Run(cfg.Name, func(t *testing.T) {
			testSharedJunction(t, func(t *testing.T, sb *schema.Builder, migrationDir string) h.DBClient {
				return h.NewPostgresClient(t, cfg, sb, migrationDir)
			})
		})
	}
}

// pairBuilder has a relation "<source>.tags" to "<target>.items" for each pair. The
// value of a pair is its junction table, or empty for the generated name.
func pairBuilder(t *testing.T, pairs map[[2]string]string) *schema.Builder {
	t.Helper()
	dir := t.TempDir()
	for pair, table := range pairs {
		for i, field := range []string{"tags", "items"} {
			content := fmt.Sprintf(`{"name": %q, "namespace": %q, "label_field": "name", "fields": [
				{"type": "string", "name": "name", "label": "Name", "sortable": true},
				{"type": "relation", "name": %q, "label": "Relation", "optional": true,
					"relation": {"schema": %q, "field": %q, "type": "m2m", "owner": %t, "junction_table": %q}}]}`,
				pair[i], pair[i]+"_rows", field, pair[1-i], []string{"items", "tags"}[i], i == 0, table)
			require.NoError(t, os.WriteFile(filepath.Join(dir, pair[i]+".json"), []byte(content), 0o600))
		}
	}
	return u.Must(schema.NewBuilderFromDir(dir))
}

func testSharedJunction(t *testing.T, create createClient) {
	post, photo := [2]string{"post", "tag"}, [2]string{"photo", "label"}
	client := create(t, pairBuilder(t, map[[2]string]string{post: ""}), t.TempDir()).C
	link := func(pair [2]string) error {
		id, err := u.Must(client.Model(pair[1])).Create(ctx, entity.New().Set("name", pair[1]))
		require.NoError(t, err)
		_, err = u.Must(client.Model(pair[0])).CreateFromJSON(ctx, fmt.Sprintf(`{"name": %q, "tags": [{"id": "%v"}]}`, pair[0], id))
		return err
	}
	linked := func(pair [2]string) int {
		records, err := u.Must(client.Model(pair[0])).Query().Select("tags").Order("name").Get(ctx)
		require.NoError(t, err)
		require.NotEmpty(t, records)
		return len(records[0].Get("tags").([]*entity.Entity))
	}
	reloadPairs := func(pairs map[[2]string]string) {
		t.Helper()
		var err error
		client, err = client.Reload(ctx, pairBuilder(t, pairs), nil, false)
		require.NoError(t, err)
		t.Cleanup(func() { _ = client.Close() })
	}
	require.NoError(t, link(post))

	// An older version accepted another relation with the same table. The relation that
	// has the table keeps it, although the other one comes first.
	reloadPairs(map[[2]string]string{post: "", photo: ""})
	assert.Equal(t, 1, linked(post))
	require.NoError(t, link(post))
	require.Error(t, link(photo), "the foreign keys belong to the other relation")

	// The way out is another table. It has columns with the same names.
	reloadPairs(map[[2]string]string{post: "", photo: "photos_labels"})
	require.NoError(t, link(photo))
	assert.Equal(t, 1, linked(photo))
	assert.Equal(t, 1, linked(post))
	reloadPairs(map[[2]string]string{post: "", photo: "photos_labels"})
	assert.Equal(t, 1, linked(photo))

	for _, name := range []string{"items_tags", "photos_labels"} {
		unique := 0
		for _, index := range table(t, client, name).Indexes {
			if index.Unique && len(index.Parts) == 2 {
				unique++
			}
		}
		assert.Equal(t, 1, unique, name)
	}
}
