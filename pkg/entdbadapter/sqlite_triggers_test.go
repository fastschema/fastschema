package entdbadapter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func priceBuilder(t *testing.T, priceType string) *schema.Builder {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"item": fmt.Sprintf(`{"name": "item", "namespace": "items", "label_field": "name", "fields": [
			{"type": "string", "name": "name", "label": "Name"},
			{"type": %q, "name": "price", "label": "Price", "optional": true}
		]}`, priceType),
		"shop": `{"name": "shop", "namespace": "shops", "label_field": "name", "fields": [
			{"type": "string", "name": "name", "label": "Name"}
		]}`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".json"), []byte(content), 0o600))
	}
	builder, err := schema.NewBuilderFromDir(dir, fs.SystemSchemaTypes...)
	require.NoError(t, err)
	return builder
}

// SQLite replaces a table to change the type of a column.
func TestSQLiteKeepsTriggersAndViews(t *testing.T) {
	ctx := context.Background()
	client, err := NewTestClient(t.TempDir(), priceBuilder(t, "int"))
	require.NoError(t, err)
	for _, statement := range []string{
		"CREATE TRIGGER on_item AFTER INSERT ON items BEGIN UPDATE items SET price = 5 WHERE id = NEW.id; INSERT INTO shops (id, name) VALUES (NEW.id, 'a;b'); END",
		"CREATE TRIGGER on_shop AFTER INSERT ON shops BEGIN UPDATE items SET name = NEW.name; END",
		"CREATE VIEW item_names AS SELECT name, price FROM items",
	} {
		_, err := client.Exec(ctx, statement)
		require.NoError(t, err)
	}

	client, err = client.Reload(ctx, priceBuilder(t, "string"), nil, false)
	require.NoError(t, err)
	defer client.Close()

	check := func() {
		_, err = client.Exec(ctx, "DELETE FROM shops; DELETE FROM items")
		require.NoError(t, err)
		_, err = client.Exec(ctx, "INSERT INTO items (id, name) VALUES (?, 'new')", "00000000-0000-0000-0000-000000000001")
		require.NoError(t, err)
		rows, err := client.Query(ctx, "SELECT name, price FROM item_names")
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, "a;b", rows[0].GetString("name"), "both triggers run")
		assert.Equal(t, "5", fmt.Sprint(rows[0].Get("price")))
	}
	check()

	// The same goes for migration files.
	generator, err := NewDBAdapter(client.Config().Clone(), priceBuilder(t, "int"))
	require.NoError(t, err)
	adapter := generator.(*Adapter)
	adapter.SetSQLDB(client.DB())
	adapter.SetDriver(client.(*Adapter).Driver())
	adapter.migrationDir = t.TempDir()
	require.NoError(t, adapter.GenerateMigrationFiles(ctx, "prices"))
	files, err := filepath.Glob(filepath.Join(adapter.migrationDir, "*.up.sql"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	content, err := os.ReadFile(files[0])
	require.NoError(t, err)
	assert.Contains(t, string(content), "CREATE TRIGGER on_item")
	assert.NotContains(t, string(content), "CREATE TRIGGER on_shop", "it is not dropped with the table")
}
