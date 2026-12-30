package schemastore

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	h "github.com/fastschema/fastschema/tests/integration/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Only the database is needed to get the schemas and the content back.
func TestRestoreIntoAnEmptyDirectory(t *testing.T) {
	onServers(t, slices.Concat(h.MysqlConfigs, h.PostgresConfigs), h.EmptyDatabase, func(t *testing.T, d *target) {
		userJSON := `{"name": "user", "namespace": "users", "label_field": "username", "fields": [
			{"type": "string", "name": "nickname", "label": "Nickname", "optional": true}]}`
		dir := appDir(t, map[string]string{"note": noteJSON, "user": userJSON})
		a := d.start(t, dir, "database")
		assert.Equal(t, []string{"1 import applied"}, a.versions())
		assert.Contains(t, a.logs(), "2 schemas are stored as version 1")
		assert.Equal(t, noteJSON, string(read(t, dir, "note")), "the files keep their format")

		a.add("note", "title", "first", "body", "text")
		require.NoError(t, a.create(tagJSON))
		renamed := strings.NewReplacer(`"title"`, `"headline"`, `"notes"`, `"memos"`).Replace(noteJSON)
		require.NoError(t, a.update("note", renamed, "title", "headline"))
		assert.Equal(t, []string{"first"}, a.values("note", "headline"))
		assert.Equal(t, []string{"1 import applied", "2 api applied", "3 api applied"}, a.versions())
		assert.Equal(t, []string{"note", "tag", "user"}, filesOf(t, schemasOf(dir)))
		assert.True(t, d.status(t, dir, "database").IsOK())
		assert.NotContains(t, a.logs(), "differ", "the files are still a copy")
		a.stop()

		empty := appDir(t, nil)
		a = d.start(t, empty, "database")
		assert.Equal(t, []string{"first"}, a.values("note", "headline"))
		user, err := a.SchemaBuilder().Schema("user")
		require.NoError(t, err)
		assert.True(t, user.HasField("nickname"))
		assert.Equal(t, []string{"note", "tag", "user"}, filesOf(t, schemasOf(empty)))
		assert.Equal(t, string(read(t, dir, "note")), string(read(t, empty, "note")))
		assert.Len(t, a.versions(), 3)
		a.stop()

		// The files are a copy, so going back needs no step.
		a = d.start(t, empty, "files")
		assert.Equal(t, []string{"first"}, a.values("note", "headline"))
		assert.Len(t, a.versions(), 3, "the copy is the same")
		a.stop()
	})
}

func read(t *testing.T, dir, name string) []byte {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(schemasOf(dir), name+".json"))
	require.NoError(t, err)
	return content
}

// The default mode has a copy in the database, which only the export reads.
func TestRestoreWithFiles(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, "files")
		a.add("note", "title", "first")
		require.NoError(t, a.create(tagJSON))
		assert.Equal(t, []string{"1 files applied", "2 files applied"}, a.versions())
		a.stop()
		a = d.start(t, dir, "files")
		assert.Len(t, a.versions(), 2)
		assert.NotContains(t, a.logs(), "schemas:")
		a.stop()

		empty := appDir(t, nil)
		a = d.start(t, empty, "files")
		assert.Contains(t, a.logs(), "fastschema schema export")
		assert.Len(t, a.versions(), 2, "the copy is not replaced by nothing")
		assert.Empty(t, filesOf(t, schemasOf(empty)))
		a.stop()

		result, err := fastschema.ExportSchemas(t.Context(), d.configFor(empty, "files"), "", 0, false)
		require.NoError(t, err)
		assert.Equal(t, 2, result.Schemas)
		assert.Empty(t, result.Backup)
		a = d.start(t, empty, "files")
		assert.Equal(t, []string{"first"}, a.values("note", "title"))
		assert.Len(t, a.versions(), 2)
		a.stop()

		// The other mode does not need the export.
		a = d.start(t, appDir(t, nil), "database")
		assert.Equal(t, []string{"first"}, a.values("note", "title"))
		assert.Equal(t, "3 import applied", a.versions()[2])
	})
}

func TestChangeOfTheStore(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		d.start(t, dir, "files").stop()

		// Until now, the files were the schemas, so a change of them counts.
		changed := strings.Replace(noteJSON, `"Body"`, `"Text"`, 1)
		write(t, dir, "note", changed)
		a := d.start(t, dir, "database")
		assert.Equal(t, []string{"1 files applied", "2 import applied"}, a.versions())
		a.stop()

		// Now the database wins. The file is not lost.
		write(t, dir, "note", noteJSON+" ")
		write(t, dir, "extra", tagJSON)
		status := d.status(t, dir, "database")
		assert.False(t, status.IsOK())
		assert.Equal(t, []string{"extra"}, status.Difference.Added)
		assert.Equal(t, []string{"note"}, status.Difference.Changed)
		a = d.start(t, dir, "database")
		assert.JSONEq(t, changed, string(read(t, dir, "note")))
		assert.Equal(t, []string{"note"}, filesOf(t, schemasOf(dir)))
		assert.Contains(t, a.logs(), "extra")
		backups, err := filepath.Glob(filepath.Join(dir, "data", "backup", "*", "extra.json"))
		require.NoError(t, err)
		assert.Len(t, backups, 1)
		require.NoError(t, a.create(tagJSON))
		a.stop()

		// With files as the store, they win again.
		write(t, dir, "note", noteJSON)
		a = d.start(t, dir, "files")
		assert.Contains(t, a.logs(), "changed: note")
		assert.Equal(t, "4 files applied", a.versions()[3])
		assert.JSONEq(t, noteJSON, string(read(t, dir, "note")))
	})
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(schemasOf(dir), name+".json"), []byte(content), 0o600))
}

func TestOldVersionsAreDeleted(t *testing.T) {
	onAllDatabases(t, func(t *testing.T, d *target) {
		for _, store := range []string{"database", "files"} {
			a := d.start(t, appDir(t, map[string]string{"note": noteJSON}), store, func(config *fs.Config) {
				config.SchemaConfig.KeepVersions = 2
			})
			for _, name := range []string{"one", "two", "three"} {
				require.NoError(t, a.create(strings.ReplaceAll(tagJSON, "tag", store+name)))
			}
			assert.Len(t, a.versions(), 2, store)
			a.stop()
		}
	})
}
