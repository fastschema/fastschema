package schemastore

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/pkg/schemastore"
	u "github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	schemaservice "github.com/fastschema/fastschema/services/schema"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const noteJSON = `{
  "name": "note", "namespace": "notes", "label_field": "title",
  "fields": [
    {"type": "string", "name": "title", "label": "Title"},
    {"type": "string", "name": "body", "label": "Body", "optional": true}
  ]
}`

const tagJSON = `{"name": "tag", "namespace": "tags", "label_field": "name", "fields": [{"type": "string", "name": "name", "label": "Name"}]}`

// target is an empty database.
type target struct {
	name   string
	config db.Config
}

// slots limits the tests that use a server at the same time, by the name of the server, and
// running limits all of them. A test that waits for a slow server does not keep the others
// from running. Most tests wait for a server or a time, so there can be more than processors.
var (
	slots   sync.Map
	running = make(chan struct{}, 16)
)

// onAllDatabases runs the test with an empty database on every server.
func onAllDatabases(t *testing.T, test func(t *testing.T, d *target)) {
	t.Helper()
	onDatabases(t, h.MysqlConfigs, h.PostgresConfigs, test)
}

// onEachKind uses one version of each kind of server, the newest. It is for the tests that
// repeat a change for many of its statements or wait for a time: with all versions, they
// would need more time than a package has.
func onEachKind(t *testing.T, test func(t *testing.T, d *target)) {
	t.Helper()
	onDatabases(t, newest(h.MysqlConfigs), newest(h.PostgresConfigs), test)
}

func newest(servers []h.DBConfig) []h.DBConfig {
	kinds := map[string]h.DBConfig{}
	for _, server := range servers {
		kinds[strings.TrimRight(server.Name, "0123456789")] = server
	}
	return slices.Collect(maps.Values(kinds))
}

func onDatabases(t *testing.T, mysql, postgres []h.DBConfig, test func(t *testing.T, d *target)) {
	t.Helper()
	t.Parallel()
	run := func(name string, create func(t *testing.T) db.Config) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			slot, _ := slots.LoadOrStore(name, make(chan struct{}, 5))
			slot.(chan struct{}) <- struct{}{}
			running <- struct{}{}
			t.Cleanup(func() { <-running; <-slot.(chan struct{}) })
			test(t, &target{name: name, config: create(t)})
		})
	}

	run("sqlite", func(t *testing.T) db.Config {
		return db.Config{Driver: "sqlite", Name: filepath.Join(t.TempDir(), "schemas.db")}
	})
	for _, server := range mysql {
		run(server.Name, func(t *testing.T) db.Config {
			return newDatabase(t, db.Config{
				Driver: "mysql", Name: "mysql", User: "root", Pass: "123", Host: "127.0.0.1", Port: strconv.Itoa(server.Port),
			}, " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci")
		})
	}
	for _, server := range postgres {
		run(server.Name, func(t *testing.T) db.Config {
			return newDatabase(t, db.Config{
				Driver: "pgx", Name: "postgres", User: "postgres", Pass: "123", Host: "127.0.0.1", Port: strconv.Itoa(server.Port),
			}, "")
		})
	}
}

// newDatabase creates a database that no other test has, and removes it after the test. The
// host is an address: with "localhost", every connection to PostgreSQL is much slower on
// Windows.
func newDatabase(t *testing.T, server db.Config, options string) db.Config {
	t.Helper()
	config := server
	config.Name = "fastschema_schemastore_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	exec := func(statements ...string) {
		admin := (&target{config: server}).connect(t)
		defer admin.Close()
		for _, statement := range statements {
			_, err := admin.DB().Exec(statement)
			assert.NoError(t, err, statement)
		}
	}
	exec("CREATE DATABASE " + config.Name + options)
	t.Cleanup(func() {
		if config.Driver == "pgx" { // Older versions cannot do it with DROP DATABASE.
			exec("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '" + config.Name + "'")
		}
		exec("DROP DATABASE " + config.Name)
	})
	return config
}

// appDir returns a directory for an app with these schema files.
func appDir(t *testing.T, schemas map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, u.MkDirs(schemasOf(dir)))
	for name, content := range schemas {
		require.NoError(t, os.WriteFile(filepath.Join(schemasOf(dir), name+".json"), []byte(content), 0o600))
	}
	return dir
}

func schemasOf(dir string) string { return filepath.Join(dir, "data", "schemas") }

func filesOf(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	require.NoError(t, err)
	return u.Map(files, func(file string) string { return strings.TrimSuffix(filepath.Base(file), ".json") })
}

type app struct {
	*fastschema.App

	t    *testing.T
	log  *logger.MockLogger
	user *fs.User // of the requests
}

func (d *target) configFor(dir, store string, change ...func(*fs.Config)) *fs.Config {
	dbConfig := d.config
	dbConfig.LogQueries = false
	dbConfig.MigrationDir = ""
	config := &fs.Config{
		Dir: dir, AppKey: strings.Repeat("k", 32), HideResourcesInfo: true, DBConfig: &dbConfig,
		Logger: logger.CreateMockLogger(true), SchemaConfig: &fs.SchemaConfig{Store: store},
	}
	for _, change := range change {
		change(config)
	}
	return config
}

// open starts the app as a server does.
func (d *target) open(t *testing.T, dir, store string, change ...func(*fs.Config)) (*app, error) {
	t.Helper()
	config := d.configFor(dir, store, change...)
	log, _ := config.Logger.(*logger.MockLogger)
	created, err := fastschema.New(config)
	if err != nil {
		return &app{t: t, log: log}, err
	}
	t.Cleanup(func() { _ = created.Shutdown() })
	_, err = created.HTTPAdaptor()
	return &app{App: created, t: t, log: log, user: &fs.User{Roles: []*fs.Role{{Root: true}}}}, err
}

func (d *target) start(t *testing.T, dir, store string, change ...func(*fs.Config)) *app {
	t.Helper()
	a, err := d.open(t, dir, store, change...)
	require.NoError(t, err, a.logs())
	return a
}

func (a *app) logs() string {
	if a.log == nil {
		return "" // The test has another logger.
	}
	lines := []string{}
	for _, message := range a.log.All() {
		if message.Type != "Debug" {
			lines = append(lines, message.String())
		}
	}
	return strings.Join(lines, "\n")
}

func (a *app) stop() {
	a.t.Helper()
	require.NoError(a.t, a.Shutdown())
}

// request is the context of a request for a schema.
type request struct {
	fs.Context

	ctx  context.Context
	name string
	file string // for an import
	user *fs.User
	log  logger.Logger
}

func (r *request) Value(key any) any            { return r.ctx.Value(key) }
func (r *request) Done() <-chan struct{}        { return r.ctx.Done() }
func (r *request) Err() error                   { return r.ctx.Err() }
func (r *request) TraceID() string              { return "" }
func (r *request) Logger() logger.Logger        { return r.log }
func (r *request) User() *fs.User               { return r.user }
func (r *request) Arg(string, ...string) string { return r.name }

func (r *request) Files() ([]*fs.File, error) {
	return []*fs.File{{Name: "a.json", Reader: strings.NewReader(r.file)}}, nil
}

func (r *request) Deadline() (time.Time, bool) { return r.ctx.Deadline() }

func (a *app) request(name string) *request {
	return &request{ctx: a.t.Context(), name: name, log: a.log, user: a.user}
}

func parse(t *testing.T, content string) *schema.Schema {
	t.Helper()
	s, err := schema.NewSchemaFromJSON(content)
	require.NoError(t, err)
	return s
}

func (a *app) create(content string) error {
	a.t.Helper()
	_, err := a.Services().Schema().Create(a.request(""), parse(a.t, content))
	return err
}

func (a *app) importSchema(content string) error {
	a.t.Helper()
	r := a.request("")
	r.file = content
	_, err := a.Services().Schema().Import(r, nil)
	return err
}

func (a *app) update(name, content string, renames ...string) error {
	a.t.Helper()
	data := updateData(a.t, content, renames...)
	_, err := a.Services().Schema().Update(a.request(name), data)
	return err
}

func updateData(t *testing.T, content string, renames ...string) *schemaservice.SchemaUpdateData {
	t.Helper()
	data := &schemaservice.SchemaUpdateData{Data: parse(t, content)}
	for i := 0; i < len(renames); i += 2 {
		data.RenameFields = append(data.RenameFields, &db.RenameItem{From: renames[i], To: renames[i+1]})
	}
	return data
}

func (a *app) add(name string, values ...any) {
	a.t.Helper()
	record := entity.New()
	for i := 0; i < len(values); i += 2 {
		record.Set(values[i].(string), values[i+1])
	}
	_, err := db.Create[*entity.Entity](a.t.Context(), a.DB(), record, name)
	require.NoError(a.t, err)
}

// values returns a field of all records.
func (a *app) values(name, field string) []string {
	a.t.Helper()
	records, err := db.Builder[*entity.Entity](a.DB(), name).Select(field).Order("id").Get(a.t.Context())
	require.NoError(a.t, err, a.logs())
	return u.Map(records, func(record *entity.Entity) string { return fmt.Sprint(record.Get(field)) })
}

// versions returns the version, source and state of all rows.
func (a *app) versions() []string { return versionsOf(a.t, a.DB()) }

func versionsOf(t *testing.T, client db.Client) []string {
	t.Helper()
	rows, err := client.DB().QueryContext(t.Context(), "SELECT version, source, state FROM _schema_versions ORDER BY version")
	require.NoError(t, err)
	defer rows.Close()
	versions := []string{}
	for rows.Next() {
		version, source, state := 0, "", ""
		require.NoError(t, rows.Scan(&version, &source, &state))
		versions = append(versions, fmt.Sprintf("%d %s %s", version, source, state))
	}
	require.NoError(t, rows.Err())
	return versions
}

// set changes a row by hand.
func (a *app) set(version int, column string, value any) {
	a.t.Helper()
	query, args := sql.Dialect(a.DB().Dialect()).Update("_schema_versions").Set(column, value).
		Where(sql.EQ("version", version)).Query()
	_, err := a.DB().DB().ExecContext(a.t.Context(), query, args...)
	require.NoError(a.t, err)
}

func (d *target) status(t *testing.T, dir, store string) *schemastore.Status {
	t.Helper()
	status, err := fastschema.ReadSchemaStatus(t.Context(), d.configFor(dir, store))
	require.NoError(t, err)
	return status
}

func encoded(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	require.NoError(t, err)
	return string(text)
}

// exec runs a statement without an app.
func (d *target) exec(t *testing.T, statement string) {
	t.Helper()
	client := d.connect(t)
	defer client.Close()
	_, err := client.DB().ExecContext(t.Context(), statement)
	require.NoError(t, err)
}

func (d *target) connect(t *testing.T) db.Client {
	t.Helper()
	config := d.config
	config.Logger, config.LogQueries = logger.CreateMockLogger(true), false
	client, err := entdbadapter.Connect(&config, u.Must(schema.NewBuilderFromSchemas("", nil)))
	require.NoError(t, err)
	return client
}

// set changes the applied versions.
func (d *target) set(t *testing.T, column, value string) {
	t.Helper()
	client := d.connect(t)
	defer client.Close()
	query, args := sql.Dialect(client.Dialect()).Update("_schema_versions").Set(column, value).
		Where(sql.EQ("state", "applied")).Query()
	_, err := client.DB().ExecContext(t.Context(), query, args...)
	require.NoError(t, err)
}
