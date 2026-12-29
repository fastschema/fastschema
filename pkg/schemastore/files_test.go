package schemastore_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const noteJSON = `{"name":"note","namespace":"notes","label_field":"title","fields":[{"type":"string","name":"title","label":"Title"}]}`

func newSchema(t *testing.T, name string) *schema.Schema {
	t.Helper()
	s, err := schema.NewSchemaFromJSON(noteJSON)
	require.NoError(t, err)
	s.Name, s.Namespace = name, name+"s"

	return s
}

// contentOf returns the files of a directory by their name.
func contentOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	files := map[string]string{}
	for _, entry := range entries {
		content, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		require.NoError(t, err)
		files[entry.Name()] = string(content)
	}

	return files
}

func newFiles(t *testing.T) (*schemastore.Files, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "schemas")
	require.NoError(t, os.Mkdir(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "note.json"), []byte(noteJSON), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte("not a schema"), 0o600))

	return schemastore.NewFiles(dir), dir
}

func backups(t *testing.T, dir string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(filepath.Dir(dir), "backup", "*"))
	require.NoError(t, err)

	return found
}

func TestFilesDraft(t *testing.T) {
	for name, options := range map[string]schemastore.DraftOptions{"in place": {}, "with a backup": {Backup: true}} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			store, dir := newFiles(t)
			before := contentOf(t, dir)
			change := func() schemastore.Draft {
				draft, err := store.NewDraft(ctx, options)
				require.NoError(t, err)
				require.NoError(t, draft.Save(newSchema(t, "tag")))
				require.NoError(t, draft.Remove("note"))
				builder, err := draft.Builder()
				require.NoError(t, err)
				require.Len(t, builder.Schemas(), 1)
				assert.Equal(t, "tag", builder.Schemas()[0].Name)
				return draft
			}

			require.NoError(t, change().Rollback(ctx, nil))
			assert.Equal(t, before, contentOf(t, dir))
			assert.Empty(t, backups(t, dir))

			draft := change()
			require.NoError(t, draft.Commit(ctx, nil))
			require.NoError(t, draft.Rollback(ctx, nil))
			assert.Equal(t, before, contentOf(t, dir))

			require.NoError(t, change().Commit(ctx, nil))
			has, err := store.Has(ctx, "note")
			require.NoError(t, err)
			assert.False(t, has)
			content, err := store.Read(ctx, "tag")
			require.NoError(t, err)
			assert.Contains(t, string(content), `"namespace": "tags"`)
			assert.Contains(t, contentOf(t, dir), "README.md")

			if !options.Backup {
				assert.Empty(t, backups(t, dir))
				return
			}
			kept := backups(t, dir)
			require.Len(t, kept, 1)
			assert.Equal(t, before, contentOf(t, kept[0]))
		})
	}
}

// After a failed Commit, the schemas are the current ones or in the backup directory.
func TestFilesDraftWithFailedCommit(t *testing.T) {
	store, dir := newFiles(t)
	draft, err := store.NewDraft(t.Context(), schemastore.DraftOptions{Backup: true})
	require.NoError(t, err)
	require.NoError(t, draft.Remove("note"))
	copies := backups(t, dir)
	require.Len(t, copies, 1)
	before := contentOf(t, dir)

	// The current files cannot be moved there.
	require.NoError(t, os.MkdirAll(filepath.Join(copies[0]+"_backup", "used"), 0o755))
	require.Error(t, draft.Commit(t.Context(), nil))
	require.NoError(t, draft.Rollback(t.Context(), nil))
	assert.Equal(t, before, contentOf(t, dir))
	assert.NoDirExists(t, copies[0])
}
