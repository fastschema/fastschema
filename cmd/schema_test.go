package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/pkg/schemastore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
)

const noteJSON = `{"name": "note", "namespace": "notes", "label_field": "title", "fields": [{"type": "string", "name": "title", "label": "Title"}]}`

// run returns the output and the exit code of "fastschema schema".
func run(t *testing.T, args ...string) (output string, code int, err error) {
	t.Helper()
	text := &bytes.Buffer{}
	app := &cli.App{
		Commands: []*cli.Command{schemaCommand()}, Writer: text, ErrWriter: text,
		ExitErrHandler: func(*cli.Context, error) {},
	}
	err = app.Run(append([]string{"fastschema", "schema"}, args...))
	if err != nil {
		code = 1
		if exit, ok := err.(cli.ExitCoder); ok {
			code = exit.ExitCode()
		}
	}
	return text.String(), code, err
}

func TestSchemaCommands(t *testing.T) {
	for _, name := range []string{"SCHEMA_STORE", "SCHEMA_KEEP_VERSIONS", "APP_DIR", "DB_DRIVER", "DB_NAME", "DB_MIGRATION_MODE", "MAIL", "AUTH", "STORAGE"} {
		t.Setenv(name, "")
	}
	t.Setenv("APP_KEY", strings.Repeat("k", 32))
	t.Setenv("APP_PORT", "1")
	dir := t.TempDir()
	schemas := filepath.Join(dir, "data", "schemas")
	require.NoError(t, os.MkdirAll(schemas, 0o755))

	output, code, _ := run(t, "status", dir)
	assert.Zero(t, code, output)
	assert.Contains(t, output, "Database: no schemas")
	assert.Contains(t, output, "neither schema files nor schemas in the database")
	assert.NotContains(t, output, "the same schemas")
	require.NoError(t, os.WriteFile(filepath.Join(schemas, "note.json"), []byte(noteJSON), 0o600))
	output, code, _ = run(t, "status", dir)
	assert.Equal(t, exitDifferent, code)
	assert.Contains(t, output, "only in the files: note")

	_, code, err := run(t, "import", dir)
	assert.Equal(t, 1, code)
	require.ErrorContains(t, err, "SCHEMA_STORE is files")

	t.Setenv("SCHEMA_STORE", "database")
	output, code, err = run(t, "import", dir)
	require.NoError(t, err)
	assert.Zero(t, code)
	assert.Contains(t, output, "Version 1 is the current one. added: note")
	output, code, _ = run(t, "status", "--json", dir)
	assert.Zero(t, code)
	status := &schemastore.Status{}
	require.NoError(t, json.Unmarshal([]byte(output), status), output)
	assert.Equal(t, "database", status.Store)
	assert.EqualValues(t, 1, status.Current.Version)
	assert.Equal(t, "cli", status.Current.Source)

	target := filepath.Join(t.TempDir(), "new", "export")
	output, code, err = run(t, "export", "--dir", target, dir)
	require.NoError(t, err)
	assert.Zero(t, code)
	assert.Contains(t, output, "Version 1 with 1 schemas")
	assert.FileExists(t, filepath.Join(target, "note.json"))

	require.NoError(t, os.WriteFile(filepath.Join(target, "note.json"), []byte(`{`), 0o600))
	_, code, err = run(t, "import", "--dir", target, dir)
	assert.Equal(t, 1, code)
	assert.ErrorContains(t, err, "note")
	_, code, err = run(t, "export", "--dir", target, dir)
	assert.Equal(t, 1, code)
	assert.ErrorContains(t, err, "--force")
	output, code, _ = run(t, "export", "--dir", target, "--force", dir)
	assert.Zero(t, code)
	assert.Contains(t, output, "that were replaced")
}

// Scripts must notice a mistake in the command.
func TestSchemaCommandsWithWrongArguments(t *testing.T) {
	t.Setenv("APP_DIR", "")
	t.Setenv("APP_PORT", "1")
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	for _, command := range []string{"status", "export", "import"} {
		_, code, err := run(t, command, missing)
		assert.Equal(t, 1, code)
		require.ErrorContains(t, err, "missing does not exist")
		assert.NoDirExists(t, missing)

		_, code, err = run(t, command, dir, "--dir", missing)
		assert.Equal(t, 1, code)
		require.ErrorContains(t, err, "before the app directory")
	}
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestImportThatRemovesASchema(t *testing.T) {
	for _, name := range []string{"SCHEMA_KEEP_VERSIONS", "APP_DIR", "DB_DRIVER", "DB_NAME", "DB_MIGRATION_MODE", "MAIL", "AUTH", "STORAGE"} {
		t.Setenv(name, "")
	}
	t.Setenv("APP_KEY", strings.Repeat("k", 32))
	t.Setenv("APP_PORT", "1")
	t.Setenv("SCHEMA_STORE", "database")
	dir, schemas := t.TempDir(), t.TempDir()
	write := func(name string) {
		require.NoError(t, os.WriteFile(filepath.Join(schemas, name+".json"), []byte(strings.ReplaceAll(noteJSON, "note", name)), 0o600))
	}
	write("note")
	output, _, err := run(t, "import", "--dir", schemas, dir)
	require.NoError(t, err)
	assert.NotContains(t, output, "not available")
	require.NoError(t, os.Remove(filepath.Join(schemas, "note.json")))
	write("memo")
	output, _, err = run(t, "import", "--dir", schemas, "--remove-missing", dir)
	require.NoError(t, err)
	assert.Contains(t, output, "The content of note is not available anymore. It stays in the tables")
}

func TestImportWithARunningServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer server.Close()
	t.Setenv("APP_API_BASE_NAME", "")
	t.Setenv("APP_PORT", server.URL[strings.LastIndex(server.URL, ":")+1:])
	_, code, err := run(t, "import", t.TempDir())
	assert.Equal(t, 1, code)
	assert.ErrorContains(t, err, "is running")
}
