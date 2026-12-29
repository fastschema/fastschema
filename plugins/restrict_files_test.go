package plugins_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/plugins"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const ownFilesPlugin = `
import { name } from './lib/name.js';
import { twice } from '/data/plugins/own/lib/twice.js';
import settings from './lib/settings.json' with { type: 'json' };

const attempt = run => { try { return run(); } catch (e) { return null; } };
const readFd = path => {
	const fd = os.open(path, os.O_RDONLY);
	if (fd < 0) return null;
	const buffer = new ArrayBuffer(100), length = os.read(fd, buffer, 0, 100);
	os.close(fd);
	return length > 0 ? String.fromCharCode(...new Uint8Array(buffer, 0, length)) : null;
};
const listed = path => { const [names, code] = os.readdir(path); return code === 0 ? names.sort().join() : null; };

const read = async input => {
	const path = input.path;
	let imported = null;
	try { imported = Object.keys(await import(path)).join(); } catch (e) {}
	return JSON.stringify({
		loadFile: attempt(() => std.loadFile(path)),
		open: attempt(() => { const f = std.open(path, 'r'); const text = f.readAsString(); f.close(); return text; }),
		fd: attempt(() => readFd(path)),
		script: attempt(() => { std.loadScript(path); return 'loaded'; }),
		stat: attempt(() => os.stat(path)[1] === 0 ? 'found' : null),
		lstat: attempt(() => os.lstat(path)[1] === 0 ? 'found' : null),
		imported,
	});
};
const list = input => listed(input.path);
const change = () => JSON.stringify({
	write: attempt(() => { const f = std.open('data/plugins/own/new.txt', 'w'); f.puts('x'); return f.close() === 0 ? 'done' : null; }),
	append: attempt(() => { const f = std.open('data/plugins/own/plugin.js', 'a'); f.puts('//'); return f.close() === 0 ? 'done' : null; }),
	update: attempt(() => { const f = std.open('data/plugins/own/plugin.js', 'r+'); f.puts('//'); return f.close() === 0 ? 'done' : null; }),
	create: attempt(() => os.open('data/new.txt', os.O_RDWR | os.O_CREAT | os.O_TRUNC, 0o644) >= 0 && 'done'),
	mkdir: attempt(() => os.mkdir('data/plugins/own/new') === 0 ? 'done' : null),
	remove: attempt(() => os.remove('data/plugins/own/lib/name.js') === 0 ? 'done' : null),
	rename: attempt(() => os.rename('data/plugins/own/lib/name.js', 'data/plugins/own/lib/other.js') === 0 ? 'done' : null),
	symlink: attempt(() => os.symlink('../../.env', 'data/plugins/own/env.txt') === 0 ? 'done' : null),
	times: attempt(() => os.utimes('data/plugins/own/plugin.js', 1000, 1000) === 0 ? 'done' : null),
});
const imports = async () => [name, twice(2), settings.limit, (await import('./lib/late.js')).late].join();
const text = () => std.loadFile('data/plugins/own/lib/note.txt');

export default { read, list, change, imports, text };
`

// createFilesPlugin creates the plugin "own" and files that do not belong to it.
func createFilesPlugin(t *testing.T, restrict bool) (string, *plugins.Plugin) {
	t.Helper()
	app, _ := newAccessPlugin(t, &fs.Config{PluginConfig: &fs.PluginConfig{RestrictFiles: restrict}}, "export default {};")
	for name, content := range map[string]string{
		"data/.env":                          "FILES_TEST=secret",
		"data/fastschema.db":                 "secret",
		"data/plugins/other/plugin.js":       "export const secret = 1;",
		"data/plugins/own-2/plugin.js":       "export const secret = 1;",
		"data/plugins/own/plugin.js":         ownFilesPlugin,
		"data/plugins/own/lib/name.js":       "export const name = 'own';",
		"data/plugins/own/lib/twice.js":      "import { two } from '../two.js';\nexport const twice = n => n * two;",
		"data/plugins/own/lib/late.js":       "export const late = 'late';",
		"data/plugins/own/lib/settings.json": `{"limit": 5}`,
		"data/plugins/own/lib/note.txt":      "a note",
		"data/plugins/own/two.js":            "export const two = 2;",
	} {
		file := filepath.Join(app.Dir(), filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
		require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	}

	plugin, err := plugins.NewPlugin(app, "data/plugins/own", nil, nil)
	require.NoError(t, err)

	return app.Dir(), plugin
}

func callFiles(t *testing.T, plugin *plugins.Plugin, name string, args ...any) map[string]any {
	t.Helper()
	result, err := plugin.InvokeJsFunc(name, args...)
	require.NoError(t, err)
	values := map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(result.(string)), &values))

	return values
}

func TestPluginReadsItsFiles(t *testing.T) {
	for _, restrict := range []bool{false, true} {
		_, plugin := createFilesPlugin(t, restrict)
		assert.Equal(t, "own,4,5,late", utils.Must(plugin.InvokeJsFunc("imports")))
		assert.Equal(t, "a note", utils.Must(plugin.InvokeJsFunc("text")))
		assert.Equal(t, ".,..,late.js,name.js,note.txt,settings.json,twice.js",
			utils.Must(plugin.InvokeJsFunc("list", map[string]any{"path": "/data/plugins/own/lib"})))
	}
}

func TestRestrictedPluginFiles(t *testing.T) {
	dir, plugin := createFilesPlugin(t, true)
	own := filepath.Join(dir, "data", "plugins", "own")
	paths := []string{
		"data/.env", "/data/.env", "./data/.env", "//data/.env", "data//.env", "/data/plugins/../.env", "data/plugins/own/../../.env",
		"../../.env", "/data/plugins/own/../../fastschema.db", "../data/.env", "../../../../data/.env", "data/fastschema.db",
		"data/plugins/other/plugin.js", "../other/plugin.js", "data/plugins/own/../other/plugin.js", "data/plugins/own-2/plugin.js",
		"DATA/.ENV", "Data/Plugins/Other/plugin.js", "data/plugins/OTHER/plugin.js", `data\.env`, `data\plugins\own\..\..\.env`,
		`..\..\.env`, "data/plugins/own/..\\..\\.env", "data/plugins/own./../../.env", "data/.env.", "data/.env ", "data/.env::$DATA",
		"data/plugins/own/env.txt", "data/plugins/own/parent/.env", "data/plugins/own/junction/.env", "data/plugins/own/absolute.txt",
		filepath.ToSlash(filepath.Join(dir, "data", ".env")), filepath.Join(dir, "data", ".env"), "/etc/passwd", "file:///data/.env",
		"/proc/self/environ", "/dev/stdin", "C:/Windows/win.ini",
	}
	if runtime.GOOS == "windows" {
		// Junctions need no permission, but links do.
		require.NoError(t, exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(own, "junction"), filepath.Join(dir, "data")).Run())
	}
	if err := os.Symlink(filepath.Join("..", "..", ".env"), filepath.Join(own, "env.txt")); err == nil {
		require.NoError(t, os.Symlink(filepath.Join("..", ".."), filepath.Join(own, "parent")))
		require.NoError(t, os.Symlink(filepath.Join(dir, "data", ".env"), filepath.Join(own, "absolute.txt")))
	} else {
		t.Logf("the system does not permit links: %v", err)
	}

	for _, path := range paths {
		for way, value := range callFiles(t, plugin, "read", map[string]any{"path": path}) {
			if link := way == "lstat" || way == "stat"; !link {
				assert.Nil(t, value, "%s of %s", way, path)
			}
		}
	}

	for path, want := range map[string]any{
		"/": ".,..,data", "/data": ".,..,plugins", "data/plugins": ".,..,own", "data/plugins/other": nil,
		"data/plugins/own/junction": nil, "data/plugins/own/parent": nil, "..": nil, "data/plugins/own/../..": ".,..,plugins",
	} {
		assert.Equal(t, want, utils.Must(plugin.InvokeJsFunc("list", map[string]any{"path": path})), path)
	}

	before := utils.Must(os.Stat(filepath.Join(own, "plugin.js"))).ModTime()
	for way, value := range callFiles(t, plugin, "change") {
		assert.Contains(t, []any{nil, false}, value, way)
	}
	assert.Equal(t, before, utils.Must(os.Stat(filepath.Join(own, "plugin.js"))).ModTime())
	assert.Equal(t, ownFilesPlugin, string(utils.Must(os.ReadFile(filepath.Join(own, "plugin.js")))))
	assert.FileExists(t, filepath.Join(own, "lib", "name.js"))
	assert.NoFileExists(t, filepath.Join(own, "new.txt"))
	assert.NoFileExists(t, filepath.Join(dir, "data", "new.txt"))
	assert.NoDirExists(t, filepath.Join(own, "new"))
}

// These parts of the config name directories and files that the app itself uses.
func TestRestrictedPluginConfig(t *testing.T) {
	for _, key := range []string{"dir", "Storage_Config", "db_config", "logger_config"} {
		script := `const Config = config => config.Set({ ` + key + `: ` + map[bool]string{true: "'x'", false: "{}"}[key == "dir"] + ` });
			export default { Config };`
		_, plugin := newAccessPlugin(t, &fs.Config{PluginConfig: &fs.PluginConfig{RestrictFiles: true}}, script)
		assert.ErrorContains(t, plugin.Config(), "can not be changed by a plugin", key)
		_, plugin = newAccessPlugin(t, &fs.Config{}, script)
		assert.NoError(t, plugin.Config(), key)
	}

	app, plugin := newAccessPlugin(t, &fs.Config{PluginConfig: &fs.PluginConfig{RestrictFiles: true}},
		`const Config = config => config.Set({ port: '9000' }); export default { Config };`)
	require.NoError(t, plugin.Config())
	assert.Equal(t, "9000", app.Config().Port)
}
