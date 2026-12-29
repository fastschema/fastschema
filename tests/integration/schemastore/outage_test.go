package schemastore

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The database is away for longer than the update waits, after a table was renamed.
func TestOutageDuringAChange(t *testing.T) {
	t.Parallel()
	for _, next := range []string{"change", "reload", "restart"} {
		t.Run(next, func(t *testing.T) {
			t.Parallel()
			withStores(t, func(t *testing.T, d *target, store string) {
				if d.name == "sqlite" {
					t.Skip("it has no server")
				}
				dir := appDir(t, map[string]string{"note": noteJSON})
				server := newProxy(t, d.config.Host+":"+d.config.Port, 5*time.Second)
				a := d.start(t, dir, store, func(config *fs.Config) { config.DBConfig.Port = server.port() })
				a.add("note", "title", "first")

				server.cutAfter("(?i)RENAME TABLE|RENAME TO|^.{0,12}commit")
				require.Error(t, a.update("note", variants()[1], "title", "headline"))
				require.True(t, server.isDown(), "the update waits for less time")
				assert.Contains(t, a.logs(), "table memos (before: notes)")
				assert.Contains(t, a.logs(), "column headline of notes (before: title)")
				err := a.create(tagJSON)
				assert.Equal(t, http.StatusServiceUnavailable, statusOf(err), "%v", err)
				require.Eventually(t, func() bool { return a.DB().DB().Ping() == nil }, 10*time.Second, 50*time.Millisecond)
				for range 30 {
					_ = a.DB().DB().Ping() // The pool has more connections that are closed.
				}

				field := "title"
				switch next {
				case "change":
					require.NoError(t, a.create(tagJSON))
				case "reload":
					require.NoError(t, a.Reload(t.Context(), nil))
				case "restart":
					a.stop()
					a = d.start(t, dir, store)
					if store == "files" {
						// Only the warning tells it.
						if d.config.Driver != "pgx" { // PostgreSQL undoes the renames by itself.
							assert.Contains(t, a.logs(), "created empty now")
							assert.Contains(t, a.logs(), "notes")
						}
						return
					}
					field = "headline" // The change is completed.
				}
				assert.Equal(t, []string{"first"}, a.values("note", field))
				require.NoError(t, a.create(strings.ReplaceAll(tagJSON, "tag", "other")))
				a.stop()
				a = d.start(t, dir, store)
				assert.Equal(t, []string{"first"}, a.values("note", field))
				assert.True(t, d.status(t, dir, store).IsOK())
			})
		})
	}
}

// A table can be missing for other reasons. The warning must not depend on a failed change.
func TestMissingTableAtTheStart(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, "files")
		assert.NotContains(t, a.logs(), "created empty now", "the first start")
		require.NoError(t, a.create(tagJSON))
		a.stop()

		// Changes of the files by hand are not a loss.
		write(t, dir, "tag", strings.NewReplacer(`"tags"`, `"labels"`).Replace(tagJSON))
		write(t, dir, "note", withField(noteJSON, `{"type": "int", "name": "stars", "label": "Stars", "optional": true}`))
		a = d.start(t, dir, "files")
		assert.NotContains(t, a.logs(), "created empty now")
		a.stop()

		d.exec(t, "ALTER TABLE labels RENAME TO marks")
		d.exec(t, "ALTER TABLE notes RENAME COLUMN stars TO points")
		a = d.start(t, dir, "files")
		assert.Contains(t, a.logs(), "created empty now, although the last schemas had them: ")
		assert.Contains(t, a.logs(), "labels")
		assert.Contains(t, a.logs(), "notes.stars")
		a.stop()
		a = d.start(t, dir, "files")
		assert.NotContains(t, a.logs(), "created empty now")
	})
}

// A version without this store only knows the files.
func TestFilesThatAnotherVersionHasChanged(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON})
		a := d.start(t, dir, "database")
		a.add("note", "title", "first")
		a.stop()
		d.exec(t, "ALTER TABLE notes RENAME COLUMN title TO headline")
		write(t, dir, "note", headline)

		a, err := d.open(t, dir, "database")
		assert.Contains(t, a.logs(), "these files differ from version 1 in the database, which the app uses: note")
		if err != nil { // A server that accepts a new column without a value starts.
			assert.ErrorContains(t, err, "schema import")
			assert.JSONEq(t, headline, string(read(t, dir, "note")))
		} else {
			a.stop()
			write(t, dir, "note", headline)
		}
		_, err = fastschema.ImportSchemas(d.configFor(dir, "database"), "", false)
		require.NoError(t, err)
		a = d.start(t, dir, "database")
		assert.Equal(t, []string{"first"}, a.values("note", "headline"))
		assert.NotContains(t, a.logs(), "differ")
	})
}
