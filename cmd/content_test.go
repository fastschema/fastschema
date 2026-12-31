package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
)

func runContent(args ...string) (string, error) {
	text := &bytes.Buffer{}
	app := &cli.App{Commands: []*cli.Command{contentCommand()}, Writer: text, ErrWriter: text, ExitErrHandler: func(*cli.Context, error) {}}
	err := app.Run(append([]string{"fastschema", "content", "versions"}, args...))
	return text.String(), err
}

// Whoever has to remove a secret must not be told that it is done if it is not.
func TestRedactCommand(t *testing.T) {
	for _, name := range []string{"SCHEMA_STORE", "SCHEMA_KEEP_VERSIONS", "APP_DIR", "DB_DRIVER", "DB_NAME", "DB_MIGRATION_MODE", "MAIL", "AUTH", "STORAGE"} {
		t.Setenv(name, "")
	}
	t.Setenv("APP_KEY", strings.Repeat("k", 32))
	t.Setenv("APP_PORT", "1")
	dir := t.TempDir()
	schemas := filepath.Join(dir, "data", "schemas")
	require.NoError(t, os.MkdirAll(schemas, 0o755))
	write := func(field string) {
		require.NoError(t, os.WriteFile(filepath.Join(schemas, "note.json"), []byte(`{"name": "note", "namespace": "notes", "label_field": "title",
			"versions": {}, "fields": [{"type": "string", "name": "title", "label": "Title"}`+field+`]}`), 0o600))
	}
	write(`, {"type": "string", "name": "remark", "label": "Remark", "optional": true}`)
	app, err := fastschema.New(&fs.Config{Dir: dir})
	require.NoError(t, err)
	_, err = db.Create[*entity.Entity](t.Context(), app.DB(), entity.New().Set("title", "a").Set("remark", "secret"), "note")
	require.NoError(t, err)
	require.NoError(t, app.Shutdown())

	write("")
	output, err := runContent("redact", "note", "comment", dir)
	require.ErrorContains(t, err, "no version")
	assert.Contains(t, output+err.Error(), "key:remark")
	_, err = runContent("redact", "nope", "comment", dir)
	require.Error(t, err)

	output, err = runContent("redact", "note", "key:remark", dir)
	require.NoError(t, err, output)
	assert.Contains(t, output, "1 version")
	_, err = runContent("redact", "note", "key:remark", dir)
	require.ErrorContains(t, err, "no version")
	assert.NotContains(t, err.Error(), "key:remark, ")
}
