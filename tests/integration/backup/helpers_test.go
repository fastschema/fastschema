package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/internal/backupkey"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/backup"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	toolservice "github.com/fastschema/fastschema/services/tool"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const passphrase = "correct horse battery"

// Most of the time of a test goes to the tables that MySQL creates, so a test only uses the
// servers that can give another result.
var (
	// kinds is for what depends on the server: the types, the locks and what a transaction
	// sees. TestEveryVersion has the other versions.
	kinds = []string{"sqlite", "mysql8", "mariadb11", "postgres18"}
	// dialects is for the logic of the app, which has the same statements for MariaDB as for
	// MySQL.
	dialects = []string{"sqlite", "mysql8", "postgres18"}
)

func TestMain(m *testing.M) {
	backupkey.WorkFactor = 10
	entdbadapter.BackupPatience = 12 * time.Second // The leases of the tests are shorter.
	os.Exit(m.Run())
}

// slots limits the tests that run at the same time.
var slots = make(chan struct{}, 6)

func parallel(t *testing.T) {
	t.Helper()
	t.Parallel()
	slots <- struct{}{}
	t.Cleanup(func() { <-slots })
}

// onEach runs the test on these servers at the same time.
func onEach(t *testing.T, servers []string, test func(t *testing.T, kind string)) {
	t.Helper()
	for _, kind := range servers {
		t.Run(kind, func(t *testing.T) {
			parallel(t)
			test(t, kind)
		})
	}
}

func newDatabase(t *testing.T, kind string) db.Config {
	t.Helper()
	server, options := db.Config{Driver: "mysql", Name: "mysql", User: "root", Pass: "123", Host: "127.0.0.1"},
		" CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"
	servers := h.MysqlConfigs
	switch {
	case kind == "sqlite":
		return db.Config{Driver: "sqlite", Name: filepath.Join(t.TempDir(), "app.db")}
	case strings.HasPrefix(kind, "postgres"):
		server, options, servers = db.Config{Driver: "pgx", Name: "postgres", User: "postgres", Pass: "123", Host: "127.0.0.1"}, "", h.PostgresConfigs
	}
	for _, s := range servers {
		if s.Name == kind {
			server.Port = strconv.Itoa(s.Port)
		}
	}
	require.NotEmpty(t, server.Port)

	config := server
	config.Name = "fastschema_backup_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	exec := func(statement string) {
		empty, err := schema.NewBuilderFromSchemas("", nil)
		require.NoError(t, err)
		admin, err := entdbadapter.Connect(&server, empty)
		require.NoError(t, err)
		defer admin.Close()
		_, err = admin.DB().Exec(statement)
		assert.NoError(t, err, statement)
	}
	exec("CREATE DATABASE " + config.Name + options)
	t.Cleanup(func() {
		if config.Driver == "pgx" { // Older versions cannot drop a database that is used.
			exec("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '" + config.Name + "'")
		}
		exec("DROP DATABASE " + config.Name)
	})
	return config
}

func appDir(t *testing.T, schemas map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(schemasOf(dir), 0o755))
	for name, content := range schemas {
		require.NoError(t, os.WriteFile(filepath.Join(schemasOf(dir), name+".json"), []byte(content), 0o600))
	}
	return dir
}

func schemasOf(dir string) string { return filepath.Join(dir, "data", "schemas") }

func configFor(dir string, database db.Config, store string) *fs.Config {
	database.MigrationDir = ""
	return &fs.Config{
		Dir: dir, AppKey: strings.Repeat("k", 32), HideResourcesInfo: true, DBConfig: &database,
		Logger: logger.CreateMockLogger(true), SchemaConfig: &fs.SchemaConfig{Store: store},
	}
}

func start(t *testing.T, config *fs.Config) *fastschema.App {
	t.Helper()
	app, err := fastschema.New(config)
	require.NoError(t, err)
	t.Cleanup(func() { _ = app.Shutdown() })
	_, err = app.HTTPAdaptor()
	require.NoError(t, err)
	return app
}

func setup(t *testing.T, app *fastschema.App) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, toolservice.Setup(ctx, app.DB(), app.Logger(), "admin", "admin@site.local", "admin-password"))
	require.NoError(t, app.UpdateCache(ctx))
}

func add(t *testing.T, client db.Client, name string, values ...any) any {
	t.Helper()
	record := entity.New()
	for i := 0; i < len(values); i += 2 {
		record.Set(values[i].(string), values[i+1])
	}
	created, err := db.Create[*entity.Entity](t.Context(), client, record, name)
	require.NoError(t, err, name)
	return created.ID()
}

func ref(id any) *entity.Entity { return entity.New(id) }

// records returns all records of a schema as they are in an answer of the API.
func records(t *testing.T, client db.Client, name string) []map[string]any {
	t.Helper()
	found, err := db.Builder[*entity.Entity](client, name).Order("id").Get(t.Context())
	require.NoError(t, err, name)
	list := []map[string]any{}
	for _, record := range found {
		data := map[string]any{}
		decoder := json.NewDecoder(strings.NewReader(string(u.Must(json.Marshal(record)))))
		decoder.UseNumber()
		require.NoError(t, decoder.Decode(&data))
		list = append(list, data)
	}
	return list
}

// column returns a query with one or more columns as text.
func column(t *testing.T, client db.Client, query string) []string {
	t.Helper()
	rows, err := client.DB().QueryContext(t.Context(), query)
	require.NoError(t, err, query)
	defer rows.Close()
	names, err := rows.Columns()
	require.NoError(t, err)
	list := []string{}
	for rows.Next() {
		values, targets := make([]any, len(names)), make([]any, len(names))
		for i := range values {
			targets[i] = &values[i]
		}
		require.NoError(t, rows.Scan(targets...))
		texts := []string{}
		for _, value := range values {
			if data, ok := value.([]byte); ok {
				value = string(data)
			}
			texts = append(texts, fmt.Sprint(value))
		}
		list = append(list, strings.Join(texts, " "))
	}
	require.NoError(t, rows.Err())
	return list
}

func create(t *testing.T, config *fs.Config) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "app"+backup.Extension)
	_, err := fastschema.CreateBackup(t.Context(), config, file, passphrase)
	require.NoError(t, err)
	return file
}
