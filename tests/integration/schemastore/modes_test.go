package schemastore

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/entdbadapter"
	"github.com/fastschema/fastschema/schema"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func manual(config *fs.Config) { config.DBConfig.MigrationMode = "manual" }

// An app from before the feature, whose migrations are applied by hand.
func TestManualMigrations(t *testing.T) {
	onAllDatabases(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, "files")
		a.add("note", "title", "first")
		a.stop()
		d.exec(t, "DROP TABLE _schema_versions")

		a = d.start(t, dir, "files", manual)
		assert.NotContains(t, a.logs(), "schemas:")
		assert.Equal(t, []string{"first"}, a.values("note", "title"))
		a.stop()

		_, err := d.open(t, dir, "database", manual)
		require.ErrorContains(t, err, "fastschema migration generate")
		require.ErrorContains(t, err, "fastschema migration up")
		status := d.status(t, dir, "database")
		assert.Nil(t, status.Current)
		assert.Equal(t, []string{"note"}, status.Difference.Added)

		// The start without manual migrations creates the table.
		d.start(t, dir, "files").stop()
		a = d.start(t, dir, "database", manual)
		assert.Equal(t, []string{"1 files applied", "2 import applied"}, a.versions())
		require.NoError(t, a.create(tagJSON), "the API always migrates")
		a.add("tag", "name", "go")
		a.stop()
		a = d.start(t, appDir(t, nil), "database", manual)
		assert.Equal(t, []string{"go"}, a.values("tag", "name"))
		a.stop()
	})
}

// Label is a schema in the code of an app.
type Label struct {
	_    any    `json:"-" fs:"name=label;namespace=labels;label_field=title"`
	ID   uint64 `json:"id"`
	Text string `json:"title"`
}

func TestSchemasInTheCode(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		withLabel := func(config *fs.Config) { config.SystemSchemas = []any{Label{}} }
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, "database", withLabel)
		a.add("label", "title", "new")
		require.NoError(t, a.create(tagJSON))
		assert.Equal(t, []string{"new"}, a.values("label", "title"))
		assert.Equal(t, []string{"note", "tag"}, filesOf(t, schemasOf(dir)))
		a.stop()

		client := d.connect(t)
		defer client.Close()
		checksum := func() (value string) {
			require.NoError(t, client.DB().QueryRow("SELECT system_checksum FROM _schema_versions WHERE version = 2").Scan(&value))
			return value
		}
		before := checksum()
		assert.Len(t, before, 64)
		a = d.start(t, dir, "database")
		assert.NotEqual(t, before, checksum(), "another app has migrated the tables")
		assert.Len(t, a.versions(), 2)
	})
}

func TestReadyClient(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		create := func(mode string) db.Client {
			builder, err := schema.NewBuilderFromDir(schemasOf(dir), fs.SystemSchemaTypes...)
			require.NoError(t, err)
			config := d.config
			config.MigrationMode, config.MigrationDir, config.LogQueries = mode, t.TempDir(), false
			config.Logger = logger.CreateMockLogger(true)
			client, err := entdbadapter.NewClient(&config, builder)
			require.NoError(t, err)
			return client
		}
		ready := func(client db.Client) func(*fs.Config) {
			return func(config *fs.Config) { config.DB, config.DBConfig = client, nil }
		}

		a := d.start(t, dir, "database", ready(create("auto")))
		a.add("note", "title", "first")
		require.NoError(t, a.create(tagJSON))
		assert.Equal(t, []string{"1 import applied", "2 api applied"}, a.versions())
		a.stop()

		// The client has the old files, but the database decides.
		write(t, dir, "note", strings.Replace(noteJSON, `"Body"`, `"Text"`, 1))
		a = d.start(t, dir, "database", ready(create("auto")))
		_, err := a.SchemaBuilder().Schema("tag")
		require.NoError(t, err)
		a.add("tag", "name", "go")
		a.stop()

		write(t, dir, "note", strings.Replace(noteJSON, `"Body"`, `"Text"`, 1))
		client := create("manual")
		_, err = d.open(t, dir, "database", ready(client))
		require.ErrorContains(t, err, "Config.DB")
		require.NoError(t, client.DB().Ping(), "the client belongs to the caller")
		require.NoError(t, client.Close())
	})
}

func manySchemas(fields int) string {
	text := &strings.Builder{}
	for i := range fields {
		fmt.Fprintf(text, `, {"type": "string", "name": "field_%d", "label": "%s", "optional": true}`, i, strings.Repeat("ä", 50000))
	}
	return strings.Replace(tagJSON, `"label": "Name"}`, `"label": "Name"}`+text.String(), 1)
}

func TestSizeOfTheSchemas(t *testing.T) {
	onAllDatabases(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, "database")
		require.NoError(t, a.create(manySchemas(3)), "more than 64 KB")
		err := a.create(strings.ReplaceAll(manySchemas(55), "tag", "big"))
		assert.Equal(t, http.StatusBadRequest, statusOf(err), "%v", err)
		assert.Contains(t, fmt.Sprint(err), "5242880")
		assert.Len(t, a.versions(), 2)
		require.NoError(t, a.create(strings.ReplaceAll(tagJSON, "tag", "small")))
		a.stop()
		a = d.start(t, dir, "database")
		_, err = a.SchemaBuilder().Schema("tag")
		require.NoError(t, err)
	})
}

func TestCommands(t *testing.T) {
	onServers(t, eachKind(), h.EmptyDatabase, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		importFrom := func(dir string, removeMissing bool) (*fastschema.SchemaImport, error) {
			return fastschema.ImportSchemas(d.configFor(dir, "database"), schemasOf(dir), removeMissing)
		}

		// Before the first start.
		status := d.status(t, dir, "database")
		assert.Nil(t, status.Current)
		_, err := fastschema.ExportSchemas(t.Context(), d.configFor(dir, "files"), "", 0, false)
		require.ErrorContains(t, err, "no schemas")
		_, err = fastschema.ImportSchemas(d.configFor(dir, "files"), "", false)
		require.ErrorContains(t, err, "SCHEMA_STORE is files")
		_, err = importFrom(appDir(t, nil), false)
		require.ErrorContains(t, err, "no schema files")
		result, err := importFrom(dir, false)
		require.NoError(t, err)
		assert.EqualValues(t, 1, result.Version)
		assert.Equal(t, []string{"note"}, result.Difference.Added)
		result, err = importFrom(dir, false)
		require.NoError(t, err)
		assert.EqualValues(t, 1, result.Version, "nothing has changed")

		a := d.start(t, dir, "database")
		a.add("note", "title", "first")
		a.stop()
		tags := appDir(t, map[string]string{"tag": tagJSON})
		_, err = importFrom(tags, false)
		require.ErrorContains(t, err, "--remove-missing")
		result, err = importFrom(tags, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"tag"}, result.Difference.Added)
		assert.Equal(t, []string{"note"}, result.Difference.Removed)
		_, err = importFrom(appDir(t, map[string]string{"bad": `{"name": "bad"}`, "tag": tagJSON}), false)
		require.Error(t, err)
		d.exec(t, "CREATE VIEW memos AS SELECT 1 AS x")
		memos := strings.NewReplacer("note", "memo", "Note", "Memo").Replace(noteJSON)
		_, err = importFrom(appDir(t, map[string]string{"memo": memos, "tag": tagJSON}), false)
		require.Error(t, err)
		status = d.status(t, tags, "database")
		assert.Equal(t, "failed", status.Last.State)
		assert.True(t, status.IsOK())
		d.exec(t, "DROP VIEW memos")
		result, err = importFrom(appDir(t, map[string]string{"note": noteJSON, "tag": tagJSON}), false)
		require.NoError(t, err)
		assert.EqualValues(t, 4, result.Version)

		a = d.start(t, dir, "database")
		assert.Equal(t, []string{"first"}, a.values("note", "title"), "the table of a removed schema stays")
		assert.Equal(t, []string{"1 cli applied", "2 cli applied", "3 cli failed", "4 cli applied"}, a.versions())
		a.stop()

		// Exports of all versions, and never over other files.
		other := appDir(t, map[string]string{"extra": tagJSON})
		_, err = fastschema.ExportSchemas(t.Context(), d.configFor(dir, "database"), schemasOf(other), 2, false)
		require.ErrorContains(t, err, "extra")
		assert.Equal(t, []string{"extra"}, filesOf(t, schemasOf(other)))
		export, err := fastschema.ExportSchemas(t.Context(), d.configFor(dir, "database"), schemasOf(other), 2, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"tag"}, filesOf(t, schemasOf(other)))
		assert.Equal(t, []string{"extra"}, filesOf(t, export.Backup))
		_, err = fastschema.ExportSchemas(t.Context(), d.configFor(dir, "database"), schemasOf(other), 9, true)
		require.ErrorContains(t, err, "no version 9")
	})
}
