package plugins_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/plugins"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const poolPlugin = `
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));

const echo = async c => {
	const id = c.Arg('id');
	await sleep(5);
	return { id, items: Array.from({ length: 50 }, (_, i) => id + '-' + i) };
};

const nothing = () => {};
const recurse = () => recurse() + 1;
const exit = () => std.exit(1);
const exitInResult = () => ({ get value() { std.exit(1); } });
const throwInResult = () => ({ get value() { throw new Error('no value'); } });

const roles = async c => {
	const items = await $db().Builder('role').Where({ name: 'listed' }).Get(c);
	return { items, ids: items.map(item => item.Get('id')), args: c.Args() };
};

const copies = async c => {
	const role = await $db().Builder('role').Where({ name: 'copied' }).First(c);
	return {
		added: { ...role, extra: 1 },
		replaced: { ...role, name: 'new' },
		defaults: { name: 'default', description: 'default', ...role },
		nested: [{ items: [{ ...role, tags: [{ ...role }] }] }],
		fromMap: { ...role.ToMap(), extra: 1 },
		other: { ...$db(), extra: 1 },
		record: role,
	};
};

const PreDBCreate = async (c, schema, data) => {
	await sleep(1);
	if (data.Get('name') === 'forbidden') {
		throw new Error('name is not allowed');
	}
};

const Config = config => config.OnPreDBCreate(PreDBCreate);
const Init = plugin => plugin.resources.Find('api').Group('pool').
	Add(echo, { get: '/echo', public: true }).
	Add(nothing, { get: '/nothing', public: true }).
	Add(roles, { get: '/roles', public: true }).
	Add(copies, { get: '/copies', public: true }).
	Add(recurse, { get: '/recurse', public: true }).
	Add(exit, { get: '/exit', public: true }).
	Add(exitInResult, { get: '/exit-in-result', public: true }).
	Add(throwInResult, { get: '/throw-in-result', public: true });

export default { Config, Init, echo, nothing, roles, copies, recurse, exit, exitInResult, throwInResult, PreDBCreate };
`

func createPoolPlugin(t testing.TB) (db.Client, http.HandlerFunc) {
	app, plugin, err := createPlugin(t, poolPlugin, nil)
	require.NoError(t, err)
	require.NoError(t, plugin.Config())
	require.NoError(t, plugin.Init())
	require.NoError(t, app.Resources().Init())
	handler, err := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: app.Resources(),
		Logger:          logger.CreateMockLogger(true),
	}).HTTPAdaptor()
	require.NoError(t, err)

	return app.DB(), handler
}

func TestPluginConcurrentRequests(t *testing.T) {
	_, handler := createPoolPlugin(t)

	var wg sync.WaitGroup
	for worker := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 8 {
				id := fmt.Sprintf("w%d-%d", worker, i)
				recorder := httptest.NewRecorder()
				handler(recorder, httptest.NewRequest("GET", "/api/pool/echo?id="+id, nil))
				body, _ := io.ReadAll(recorder.Body)
				assert.Equal(t, 200, recorder.Code, string(body))
				assert.Contains(t, string(body), `"id":"`+id+`"`)
				assert.Contains(t, string(body), `"`+id+`-49"`)
			}
		}()
	}
	wg.Wait()
}

func TestPluginAsyncHook(t *testing.T) {
	client, _ := createPoolPlugin(t)

	_, err := db.Create[*fs.Role](t.Context(), client, entity.New().Set("name", "forbidden"))
	require.ErrorContains(t, err, "name is not allowed")

	_, err = db.Create[*fs.Role](t.Context(), client, entity.New().Set("name", "allowed"))
	require.NoError(t, err)
}

// Records keep their data in objects and arrays of a script, and values from Go have
// no properties of qjs.
func TestPluginResultWithRecords(t *testing.T) {
	client, handler := createPoolPlugin(t)
	role, err := db.Create[*fs.Role](t.Context(), client, entity.New().Set("name", "listed"))
	require.NoError(t, err)

	recorder := httptest.NewRecorder()
	handler(recorder, httptest.NewRequest("GET", "/api/pool/roles?page=1", nil))
	require.Equal(t, 200, recorder.Code, recorder.Body.String())
	var result struct {
		Data struct {
			Items []map[string]any  `json:"items"`
			IDs   []string          `json:"ids"`
			Args  map[string]string `json:"args"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result), recorder.Body.String())
	require.Len(t, result.Data.Items, 1)
	assert.Equal(t, "listed", result.Data.Items[0]["name"])
	assert.Equal(t, role.ID.String(), result.Data.Items[0]["id"])
	assert.Equal(t, []string{role.ID.String()}, result.Data.IDs)
	assert.Equal(t, map[string]string{"page": "1"}, result.Data.Args)
}

// A copy of a record has its fields and the changes of the script.
func TestPluginResultWithCopies(t *testing.T) {
	client, handler := createPoolPlugin(t)
	role, err := db.Create[*fs.Role](t.Context(), client, entity.New().Set("name", "copied"))
	require.NoError(t, err)

	recorder := httptest.NewRecorder()
	handler(recorder, httptest.NewRequest("GET", "/api/pool/copies", nil))
	require.Equal(t, 200, recorder.Code, recorder.Body.String())
	var result struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))

	record, ok := result.Data["record"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, role.ID.String(), record["id"])
	with := func(changes map[string]any) map[string]any {
		copied := maps.Clone(record)
		maps.Copy(copied, changes)
		return copied
	}
	assert.Equal(t, with(map[string]any{"extra": 1.0}), result.Data["added"])
	assert.Equal(t, with(map[string]any{"name": "new"}), result.Data["replaced"])
	assert.Equal(t, with(map[string]any{"description": "default"}), result.Data["defaults"])
	assert.Equal(t, []any{map[string]any{"items": []any{with(map[string]any{"tags": []any{record}})}}}, result.Data["nested"])
	assert.Equal(t, with(map[string]any{"extra": 1.0}), result.Data["fromMap"])
	assert.Equal(t, map[string]any{"extra": 1.0}, result.Data["other"])
}

func TestPluginResourceWithoutResult(t *testing.T) {
	_, handler := createPoolPlugin(t)
	for range 3 {
		recorder := httptest.NewRecorder()
		handler(recorder, httptest.NewRequest("GET", "/api/pool/nothing", nil))
		assert.Equal(t, 200, recorder.Code, recorder.Body.String())
	}
}

// A call that fails must not affect the next calls.
func TestPluginCallsAfterFailure(t *testing.T) {
	_, handler := createPoolPlugin(t)
	call := func(path string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler(recorder, httptest.NewRequest("GET", "/api/pool/"+path, nil))

		return recorder
	}

	for _, path := range []string{"recurse", "exit", "exit-in-result", "throw-in-result"} {
		t.Run(path, func(t *testing.T) {
			for range 3 {
				assert.Equal(t, 500, call(path).Code)

				recorder := call("echo?id=next")
				assert.Equal(t, 200, recorder.Code, recorder.Body.String())
			}
		})
	}
}

const slowPlugin = `
import * as os from 'qjs:os';

let ticks = 0;
const sleep = ms => new Promise(resolve => os.setTimeout(resolve, ms));
const loop = () => { while (true) {} };
const asyncLoop = async () => { while (true) { ticks++; await sleep(1); } };
const never = () => new Promise(() => {});
const loopInResult = () => ({ get value() { while (true) {} } });
const count = async () => { const before = ticks; await sleep(50); return ticks - before; };

const Init = plugin => plugin.resources.Find('api').Group('slow').
	Add(loop, { get: '/loop', public: true }).
	Add(asyncLoop, { get: '/async-loop', public: true }).
	Add(never, { get: '/never', public: true }).
	Add(loopInResult, { get: '/loop-in-result', public: true }).
	Add(count, { get: '/count', public: true });

export default { Init, loop, asyncLoop, never, loopInResult, count };
`

func TestPluginTimeout(t *testing.T) {
	app, plugin, err := createPlugin(t, slowPlugin, nil)
	require.NoError(t, err)
	require.NoError(t, plugin.Init())
	require.NoError(t, app.Resources().Init())
	app.Config().PluginTimeout = 1
	handler, err := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: app.Resources(),
		Logger:          logger.CreateMockLogger(true),
	}).HTTPAdaptor()
	require.NoError(t, err)

	call := func(path string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler(recorder, httptest.NewRequest("GET", "/api/slow/"+path, nil))

		return recorder
	}

	for _, path := range []string{"loop", "async-loop", "never", "loop-in-result"} {
		t.Run(path, func(t *testing.T) {
			start := time.Now()
			recorder := call(path)
			assert.Equal(t, 500, recorder.Code)
			assert.Contains(t, recorder.Body.String(), "interrupted")
			assert.Less(t, time.Since(start), 10*time.Second)

			// The stopped function must not go on during the next call.
			recorder = call("count")
			assert.Equal(t, 200, recorder.Code, recorder.Body.String())
			assert.JSONEq(t, `{"data":0}`, recorder.Body.String())
		})
	}
}

// The memory of a plugin must not depend on the number of calls.
func TestPluginMemory(t *testing.T) {
	_, handler := createPoolPlugin(t)
	call := func(path string, code, times int) uint64 {
		for range times {
			recorder := httptest.NewRecorder()
			handler(recorder, httptest.NewRequest("GET", "/api/pool/"+path, nil))
			require.Equal(t, code, recorder.Code)
		}
		runtime.GC()
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)

		return stats.HeapAlloc
	}

	before := call("nothing", 200, 200)
	after := call("nothing", 200, 400)
	t.Logf("heap: %d KB, then %d KB", before/1024, after/1024)
	assert.Less(t, after, before+1<<20)

	for _, path := range []string{"exit-in-result", "throw-in-result"} {
		before := call(path, 500, 5)
		after := call(path, 500, 20)
		t.Logf("%s: heap: %d KB, then %d KB", path, before/1024, after/1024)
		assert.Less(t, after, before+4<<20, path)
	}
}

func BenchmarkPluginResource(b *testing.B) {
	_, handler := createPoolPlugin(b)
	b.ReportAllocs()
	for b.Loop() {
		handler(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/pool/nothing", nil))
	}
}

func TestManagerOrderAndOtherFiles(t *testing.T) {
	app := createApp()
	pluginsDir := filepath.Join(app.Dir(), "data", "plugins")
	names := []string{"a", "b", "c", "d", "e", "f"}
	for _, name := range names {
		require.NoError(t, os.MkdirAll(filepath.Join(pluginsDir, name), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(pluginsDir, name, "plugin.js"), fmt.Appendf(nil,
			"const Config = config => config.AddSchemas({ name: '%[1]s', namespace: '%[1]s', label_field: 'id', fields: [] });\nexport default { Config };", name,
		), 0600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(pluginsDir, "README.md"), []byte("My plugins"), 0600))
	require.NoError(t, os.MkdirAll(filepath.Join(pluginsDir, ".git"), 0755))

	manager, err := plugins.NewManager(app, pluginsDir, nil)
	require.NoError(t, err)
	require.NoError(t, manager.Config())

	order := []string{}
	for _, s := range app.Config().SystemSchemas {
		order = append(order, s.(*schema.Schema).Name)
	}
	assert.Equal(t, names, order)
}
