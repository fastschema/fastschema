package schemastore

import (
	"strings"
	"testing"

	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const marksField = `{"type": "relation", "name": "marks", "label": "Marks", "optional": true, "relation":
	{"schema": "tag", "field": "marked", "type": "m2m", "owner": true, "optional": true, "junction_table": "links"}}`

// On most servers, Notes and Archive are other tables than notes and archive.
func TestNamespaceInAnotherCase(t *testing.T) {
	for _, store := range []string{"files", "database"} {
		t.Run(store, func(t *testing.T) {
			onEachKind(t, func(t *testing.T, d *target) {
				if d.name == "sqlite" {
					t.Skip("it has no such names")
				}
				archive := strings.NewReplacer(`"tag"`, `"archive"`, `"tags"`, `"archive"`).Replace(tagJSON)
				dir := appDir(t, map[string]string{"note": noteJSON, "tag": tagJSON, "archive": archive})
				a := d.start(t, dir, store)
				a.add("note", "title", "first")
				a.add("archive", "name", "old")
				check := func() {
					assert.Equal(t, []string{"first"}, a.values("note", "title"))
					assert.Equal(t, []string{"old"}, a.values("archive", "name"))
				}
				d.exec(t, "CREATE VIEW links AS SELECT 1 AS x")
				for _, namespace := range []string{"Archive", "Notes"} {
					require.Error(t, a.update("note", withField(strings.ReplaceAll(noteJSON, `"notes"`, `"`+namespace+`"`), marksField)))
					check()
				}
				require.NoError(t, a.create(strings.ReplaceAll(tagJSON, "tag", "other")))
				a.stop()
				a = d.start(t, dir, store)
				check()
				d.exec(t, "DROP VIEW links")
				require.NoError(t, a.update("note", strings.ReplaceAll(noteJSON, `"notes"`, `"Notes"`)))
				check()
			})
		})
	}
}

// A file that was edited by hand stops every change, until the change that corrects it.
func TestCorrectionOfAnotherSchema(t *testing.T) {
	onEachKind(t, func(t *testing.T, d *target) {
		dir := appDir(t, map[string]string{"note": noteJSON, "tag": tagJSON})
		a := d.start(t, dir, "files")
		a.add("note", "title", "first")
		a.add("tag", "name", "go")
		d.exec(t, "CREATE VIEW links AS SELECT 1 AS x")
		write(t, dir, "tag", strings.ReplaceAll(tagJSON, `"tags"`, `"links"`))
		require.Error(t, a.update("note", variants()[1], "title", "headline"))
		require.NoError(t, a.update("tag", tagJSON))
		assert.Equal(t, []string{"first"}, a.values("note", "title"))
	})
}

// The process was killed after the renames. An older version has then used the files and
// created the tables with the old names again.
func TestOlderVersionAfterAnInterruptedChange(t *testing.T) {
	for name, used := range map[string]bool{"empty table": false, "table with records": true} {
		t.Run(name, func(t *testing.T) {
			onEachKind(t, func(t *testing.T, d *target) {
				dir := appDir(t, map[string]string{"note": noteJSON, "tag": tagJSON})
				a := d.start(t, dir, "database")
				a.add("note", "title", "first")
				d.exec(t, "CREATE VIEW links AS SELECT 1 AS x")
				require.Error(t, a.update("note", withField(strings.ReplaceAll(noteJSON, `"notes"`, `"memos"`), marksField)))
				a.stop()
				d.exec(t, "ALTER TABLE notes RENAME TO memos")
				a = d.start(t, dir, "files")
				if used {
					a.add("note", "title", "second")
				}
				a.set(2, "changes", `{"planned":[{"type":"table","from":"notes","to":"memos"}],"renamed":true}`)
				a.set(2, "state", "pending")
				a.stop()
				d.expireLease(t)

				a = d.start(t, dir, "database")
				assert.Equal(t, []string{utils.If(used, "second", "first")}, a.values("note", "title"))
				if used {
					assert.Contains(t, a.logs(), "both names exist: table memos (before: notes)")
				}
				assert.NoError(t, a.create(strings.ReplaceAll(tagJSON, "tag", "other")))
			})
		})
	}
}
