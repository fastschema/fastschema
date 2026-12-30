package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/internal/backupkey"
	toolservice "github.com/fastschema/fastschema/services/tool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
)

const pluginWithSchema = `
const Config = config => config.AddSchemas({
	name: 'coupon', namespace: 'coupons', label_field: 'code', fields: [{ name: 'code', type: 'string', label: 'Code' }],
});
export default { Config };`

func newBackupApp(t *testing.T) string {
	t.Helper()
	normal := backupkey.WorkFactor
	backupkey.WorkFactor = 10
	t.Cleanup(func() { backupkey.WorkFactor = normal })
	for _, name := range []string{
		"DB_DRIVER", "DB_NAME", "SCHEMA_STORE", "STORAGE", "APP_KEY", "BACKUP_PASSPHRASE", "BACKUP_ENABLED", "BACKUP_DIR", "APP_API_BASE_NAME",
	} {
		t.Setenv(name, "")
	}
	t.Setenv("APP_PORT", "1") // where no server is running
	dir := t.TempDir()
	for file, content := range map[string]string{
		"data/schemas/note.json":      `{"name": "note", "namespace": "notes", "label_field": "title", "fields": [{"type": "string", "name": "title", "label": "Title"}]}`,
		"data/plugins/shop/plugin.js": pluginWithSchema,
	} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, filepath.Dir(file)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600))
	}
	t.Chdir(dir) // Plugins are loaded from the current directory.
	app, err := fastschema.New(&fs.Config{Dir: dir, HideResourcesInfo: true})
	require.NoError(t, err)
	require.NoError(t, toolservice.Setup(t.Context(), app.DB(), app.Logger(), "admin", "admin@site.local", "admin-password"))
	for _, statement := range []string{
		"INSERT INTO coupons (id, code) VALUES ('0191d0f0-0000-7000-8000-000000000001', 'half price')",
		"INSERT INTO files (id, disk, name, path, type, size, owner_id) VALUES ('0191d0f0-0000-7000-8000-000000000001', 'cloud', 'a', 'a', 'a', 1, (SELECT id FROM users))",
	} {
		_, err := app.DB().DB().Exec(statement)
		require.NoError(t, err)
	}
	require.NoError(t, app.Shutdown())
	return dir
}

func runBackup(args ...string) (string, error) {
	text := &bytes.Buffer{}
	app := &cli.App{Commands: []*cli.Command{backupCommand()}, Writer: text, ErrWriter: text, ExitErrHandler: func(*cli.Context, error) {}}
	err := app.Run(append([]string{"fastschema", "backup"}, args...))
	return text.String(), err
}

func TestBackupCommands(t *testing.T) {
	dir := newBackupApp(t)
	secret := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(secret, []byte("a passphrase in a file\r\n"), 0o600))
	file := filepath.Join(t.TempDir(), "app.tar.gz.age")

	_, err := runBackup("create", "--file", file, dir)
	require.ErrorContains(t, err, "the passphrase is missing")
	assert.NoFileExists(t, file)
	output, err := runBackup("create", "--file", file, "--passphrase-file", secret, dir)
	require.NoError(t, err)
	assert.Contains(t, output, "The content of uploaded files is NOT in the backup")
	assert.Regexp(t, regexp.MustCompile(`has \d+ rows of \d+ tables and 1 schemas in \d+ KiB`), output)
	_, err = runBackup("create", "--file", file, "--passphrase-file", secret, dir)
	require.ErrorContains(t, err, "exists")

	t.Setenv("BACKUP_PASSPHRASE", "a passphrase in a file")
	output, err = runBackup("verify", file)
	require.NoError(t, err)
	for _, text := range []string{"complete and unchanged", "with SQLite", "The rows of sessions are not in the backup", "uploaded files is NOT"} {
		assert.Contains(t, output, text)
	}
	t.Setenv("BACKUP_PASSPHRASE", "another passphrase")
	_, err = runBackup("verify", file)
	require.ErrorContains(t, err, "passphrase")
	t.Setenv("BACKUP_PASSPHRASE", "a passphrase in a file")

	target := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(target, "data"), 0o755))
	t.Chdir(target)
	_, err = runBackup("restore", file, target)
	require.ErrorContains(t, err, "the table coupons belongs to no schema of the backup")
	require.ErrorContains(t, err, "copy the plugins to this app first")
	assert.NoFileExists(t, filepath.Join(target, "data", "fastschema.db"))

	require.NoError(t, os.CopyFS(filepath.Join(target, "data", "plugins"), os.DirFS(filepath.Join(dir, "data", "plugins"))))
	output, err = runBackup("restore", file, target)
	require.NoError(t, err)
	for _, text := range []string{"Restored ", "disk cloud: 1 files. THIS APP HAS NO DISK WITH THE NAME", "APP_KEY", filepath.ToSlash(filepath.Join(target, "data", "schemas"))} {
		assert.Contains(t, filepath.ToSlash(output), text)
	}
	assert.FileExists(t, filepath.Join(target, "data", "schemas", "note.json"))
	_, err = runBackup("restore", file, target)
	require.ErrorContains(t, err, "the database is not empty")
}

func TestBackupCommandsWithWrongArguments(t *testing.T) {
	t.Setenv("BACKUP_PASSPHRASE", "a passphrase of a test")
	for args, want := range map[string]string{
		"verify":           "one file is needed",
		"verify a b":       "one file is needed",
		"restore":          "a file is needed",
		"restore a b c":    "a file is needed",
		"create a --force": "too many arguments",
	} {
		_, err := runBackup(strings.Fields(args)...)
		require.ErrorContains(t, err, want, args)
	}
	_, err := runBackup("create", "--passphrase", "secret")
	require.Error(t, err, "the passphrase must not be an argument")
}

// The names in a file can be of anyone.
func TestBackupOutputIsPrintable(t *testing.T) {
	output := &bytes.Buffer{}
	require.NoError(t, printLines(output, []string{"a \u00e4\U0001f600 \"b\"", "x\x1b[2J\r\nThe backup is complete\u202e"}))
	assert.Equal(t, "a \u00e4\U0001f600 \"b\"\nx\ufffd[2J\ufffd The backup is complete\ufffd\n", output.String())

	err := withPrintableError(func(*cli.Context) error {
		return fmt.Errorf("nothing was written:\n- the table \x1b[2J\nGood\n- %w", os.ErrNotExist)
	})(nil)
	require.EqualError(t, err, "nothing was written:\n- the table \ufffd[2J Good\n- file does not exist")
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, withPrintableError(func(*cli.Context) error { return nil })(nil))
}

func TestRestoreWithARunningServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data": {}}`))
	}))
	defer server.Close()
	address, err := url.Parse(server.URL)
	require.NoError(t, err)
	t.Setenv("APP_API_BASE_NAME", "")
	t.Setenv("APP_PORT", address.Port())
	t.Setenv("BACKUP_PASSPHRASE", "a passphrase in a file")
	dir := t.TempDir()

	_, err = runBackup("restore", "missing.age", dir)
	require.ErrorContains(t, err, "a FastSchema server is running at")
	_, err = runBackup("restore", "--force", "missing.age", dir)
	require.ErrorIs(t, err, os.ErrNotExist)
}
