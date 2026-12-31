package plugins_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/plugins"
	"github.com/fastschema/qjs"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// objectsPlugin collects the names of everything that it can reach. walk goes through
// properties, and calls the functions that only return something.
const objectsPlugin = `
const seen = {};
const note = (place, name) => { (seen[place] ??= new Set()).add(name); };
const names = value => {
	const all = new Set();
	for (let p = value; p && ![Object.prototype, Array.prototype, Function.prototype, Error.prototype, Date.prototype, ArrayBuffer.prototype].includes(p); p = Object.getPrototypeOf(p)) {
		Object.getOwnPropertyNames(p).forEach(name => all.add(name));
	}
	return [...all];
};
const calls = ['User', 'Logger', 'Args', 'Payload', 'Resource', 'Result', 'Files', 'ToMap', 'Done', 'Deadline', 'Err', 'WithContext'];
const walk = (place, value, depth = 0) => {
	if (value === null || typeof value !== 'object' || depth > 12) return;
	if (Array.isArray(value)) { value.forEach(item => walk(place + '[]', item, depth + 1)); return; }
	for (const name of names(value)) {
		if (name === '__go_value') continue; // a script can not read it
		const property = value[name];
		if (typeof property !== 'function') { note(place, name); walk(place + '.' + name, property, depth + 1); continue; }
		note(place, name + '()');
		if (calls.includes(name)) { try { walk(place + '.' + name + '()', property(), depth + 1); } catch (e) {} }
	}
};
const report = () => JSON.stringify(Object.fromEntries(Object.entries(seen).map(([place, all]) => [place, [...all].sort()])));
const flush = () => { const text = report(); for (const key in seen) delete seen[key]; $collect(text); };

const PreDBQuery = (c, option) => { walk('context', c); walk('option', option); flush(); };
const PostDBQuery = (c, option, entities) => { walk('context', c); walk('option', option); walk('entity', entities[0]); flush(); };
const PreDBExec = (c, option) => { walk('context', c); walk('option', option); flush(); };
const PostDBExec = (c, option, result) => { walk('context', c); walk('option', option); walk('execResult', result); flush(); };
const PreDBCreate = (c, schema, data) => { walk('context', c); walk('schema', schema); walk('entity', data); flush(); };
const PostDBCreate = (c, schema, data, id) => { walk('context', c); walk('schema', schema); walk('entity', data); walk('id', id); flush(); };
const PreDBUpdate = (c, schema, predicates, data) => { walk('context', c); walk('schema', schema); walk('predicates', predicates); walk('entity', data); flush(); };
const PostDBUpdate = (c, schema, predicates, data, before) => { walk('context', c); walk('schema', schema); walk('predicates', predicates); walk('entity', data); walk('entity', before[0]); flush(); };
const PreDBDelete = (c, schema, predicates) => { walk('context', c); walk('schema', schema); walk('predicates', predicates); flush(); };
const PostDBDelete = (c, schema, predicates, before) => { walk('context', c); walk('schema', schema); walk('predicates', predicates); walk('entity', before[0]); flush(); };
const PreUserRegister = (c, input) => { walk('context', c); walk('input', input); flush(); };
const Resolve = c => { walk('request', c); flush(); };

const Config = config => {
	walk('config', config);
	for (const hook of [PreDBQuery, PostDBQuery, PreDBExec, PostDBExec, PreDBCreate, PostDBCreate, PreDBUpdate, PostDBUpdate, PreDBDelete, PostDBDelete, PreUserRegister]) {
		config['On' + hook.name](hook);
	}
	config.OnPreResolve(Resolve);
	config.OnPostResolve(Resolve);
	config.AddJob({ name: 'job', schedule: '@daily', run: Job });
	flush();
};
const Job = (c, job) => { walk('context', c); walk('job', job); walk('global.$context', $context()); globals(); flush(); };
const globals = () => {
	walk('db', $db());
	walk('builder', $db().Builder('role'));
	walk('logger', $logger());
	walk('files', $files());
	walk('mailer', $mailer());
};
const route = c => {
	globals();
	walk('request', c);
	for (const name of ['user', 'file', 'app', 'config', 'nested', 'inside', 'entity', 'reader', 'function', 'channel', 'thing']) {
		walk('request.Local(' + name + ')', c.Local(name));
		if (c.Value(name) !== undefined) walk('request.Local(' + name + ')', c.Value(name));
	}
	const db = $db();
	walk('execResult', db.Exec(c, 'UPDATE roles SET description = ? WHERE name = ?', ['x', 'none']));
	walk('entity', db.Query(c, 'SELECT * FROM roles', [])[0]);
	const tx = db.Tx(c);
	walk('db', tx);
	const name = 'one ' + c.TraceID();
	const role = tx.Create(c, 'role', { name });
	walk('entity', role);
	const builder = () => tx.Builder('role').Where({ name });
	walk('builder', builder().Limit(1).Offset(0).Select(['id', 'name']));
	walk('entity', builder().Update(c, { description: 'y' })[0]);
	for (const found of [builder().Get(c)[0], builder().First(c), builder().Only(c)]) walk('entity', found);
	walk('entity', role.Set('nested', tx.Create(c, 'role', { name: 'two ' + c.TraceID() })));
	walk('entity', role.Get('nested'));
	builder().Delete(c);
	tx.Commit();
	flush();
	return 'done';
};
const Init = plugin => {
	walk('init', plugin);
	const group = plugin.resources.Find('api').Group('walk');
	walk('init.resources', group.Add(route, { post: '/', public: true }));
	flush();
};

export default {
	Config, Init, Job, route, Resolve, PreDBQuery, PostDBQuery, PreDBExec, PostDBExec, PreDBCreate, PostDBCreate, PreDBUpdate, PostDBUpdate,
	PreDBDelete, PostDBDelete, PreUserRegister,
};
`

const (
	contextNames = "Deadline() Done() Err() User() Value()"
	requestNames = " Arg() ArgInt() Args() AuthToken() Files() Local() Logger() Next() Payload() Redirect() Resource() Result() TraceID()"
	schemaNames  = "db disable_timestamp fields is_junction_schema is_system_schema label_field name namespace primary_field settings versions"
	roleNames    = "created_at deleted_at description id name permissions root rule system updated_at users"
	userNames    = "active avatar avatar_id bio created_at deleted_at email files first_name id last_name password provider " +
		"provider_id provider_profile_image provider_username role_ids roles tokens_valid_after updated_at username"
	fileNames = "created_at deleted_at disk error id name owner owner_id path size thumbnails type updated_at url users"
)

// reachable has everything that a plugin with restricted files can get from Go. Functions
// have a pair of brackets, everything else is data.
//
// A new name belongs here only if it cannot lead to a file of the server: no path that is
// opened, no reader, no writer and no object that has more functions than listed.
var reachable = map[string]string{
	"config": "AddJob() AddSchemas() OnPostDBCreate() OnPostDBDelete() OnPostDBExec() OnPostDBQuery() OnPostDBUpdate() " +
		"OnPostResolve() OnPreDBCreate() OnPreDBDelete() OnPreDBExec() OnPreDBQuery() OnPreDBUpdate() OnPreResolve() " +
		"OnPreUserRegister() Set()",
	"init":           "resources",
	"init.resources": "Add() Find() Group()",

	"global.$context": "constructor() proxyId toString()", // hides the object of Go

	// The context of a hook can also be the one of a request.
	"context": contextNames + requestNames,
	"request": contextNames + requestNames,
	"job":     "lastSuccessAt name scheduledAt",
	"input":   "email is_oauth profile provider provider_id username",

	"db":         "Builder() Commit() Create() Exec() Query() Rollback() Tx()",
	"builder":    "Count() Create() Delete() First() Get() Limit() Offset() Only() Select() Update() Where()",
	"execResult": "LastInsertId() RowsAffected()",
	"entity":     "Get() Set() ToJSON() ToMap()",
	"logger":     "DPanic() Debug() Error() Errorf() Fatal() Info() Infof() Panic() Warn() WithContext()",
	"files":      "Thumbnail() URL()",
	"mailer":     "Send()",
	"channel":    "canReceive canSend capacity() close() elementType length() receive() type",

	"option":    "args column columns limit offset order predicates query schema unique",
	"predicate": "and field operator or value",
	"schema":    schemaNames,
	"schema.db": "indexes",
	"index":     "columns name unique",
	"field": "db default enums filterable getter immutable is_locked is_system_field label multiple name optional relation " +
		"renderer server_name setter size sortable type unique validation",
	"field.db":         "attr collation increment key",
	"field.enum":       "label value",
	"field.renderer":   "class settings",
	"field.validation": "max max_length message min min_length not_empty pattern",
	"field.relation":   "field junction_table on_delete on_update optional owner schema source_column target_column type",
	"user":             userNames,
	"role":             roleNames,
	"permission":       "created_at deleted_at id modifier resource role role_id updated_at value",
	"file":             fileNames,
	"result":           "data error",
	"error":            "message stack",
}

// ownData matches the places of values that the app or a user has chosen.
var ownData = regexp.MustCompile(`Local\(|ToMap\(\)|^input\.profile|^option\.args|Args\(\)$|settings`)

// kindOf returns the entry of reachable for a place such as request.User().roles[].
func kindOf(place string) string {
	for _, kind := range []struct{ pattern, name string }{
		{`Logger\(\)$|WithContext\(\)$`, "logger"},
		{`Done\(\)$`, "channel"},
		{`Payload\(\)$`, "entity"},
		{`Resource\(\)$`, "init.resources"},
		{`(User\(\)|Local\(user\)|users\[\]|owner)$`, "user"},
		{`roles\[\]$`, "role"},
		{`permissions\[\]$`, "permission"},
		{`(Files\(\)\[\]|Local\(file\)|files\[\]|avatar)$`, "file"},
		{`Result\(\)$`, "result"},
		{`Result\(\)\.error$`, "error"},
		{`predicates(\[\])+(\.(and|or)\[\])*$|\.predicates\[\](\.(and|or)\[\])*$`, "predicate"},
		{`^option\.schema$`, "schema"},
		{`schema\.db$`, "schema.db"},
		{`schema\.db\.indexes\[\]$`, "index"},
		{`schema\.fields\[\]$`, "field"},
		{`fields\[\]\.db$`, "field.db"},
		{`fields\[\]\.enums\[\]$`, "field.enum"},
		{`fields\[\]\.renderer$`, "field.renderer"},
		{`fields\[\]\.validation$`, "field.validation"},
		{`fields\[\]\.relation$`, "field.relation"},
	} {
		if regexp.MustCompile(kind.pattern).MatchString(place) {
			return kind.name
		}
	}

	return place
}

type walkedThing struct {
	Name   string `json:"name"`
	File   *os.File
	Write  func(string) error
	Next   *walkedThing
	Inner  context.Context
	Logger logger.Logger
}

func (walkedThing) Open(string) (*os.File, error) { return nil, nil }

func TestReachableObjects(t *testing.T) {
	collected := map[string][]string{}
	app, plugin := newObjectsPlugin(t, true, objectsPlugin, func(text string) {
		places := map[string][]string{}
		assert.NoError(t, json.Unmarshal([]byte(text), &places))
		for place, names := range places {
			collected[place] = append(collected[place], names...)
		}
	})

	admin := utils.Must(db.Create[*fs.Role](t.Context(), app.DB(), map[string]any{"name": "Admin", "root": true}))
	admin.Permissions = []*fs.Permission{{Resource: "api.walk"}}
	file := utils.Must(os.Open(filepath.Join(app.Dir(), "data", "plugins", "test-plugin", "plugin.js")))
	defer file.Close()
	thing := &walkedThing{Name: "outer", File: file, Write: func(string) error { return nil }, Inner: t.Context(), Logger: app.Logger()}
	thing.Next = &walkedThing{Name: "inner", File: file}

	server := newObjectsServer(t, app, func(c fs.Context) {
		c.Local("user", &fs.User{ID: uuid.New(), Roles: []*fs.Role{admin}, Files: []*fs.File{{Reader: file}}})
		c.Local("file", &fs.File{Name: "x", Reader: file})
		c.Local("app", app)
		c.Local("config", app.Config())
		c.Local("nested", map[string]any{"file": file, "list": []any{file, thing}, "context": c})
		c.Local("inside", context.WithValue(c, contextKey{}, 1))
		c.Local("entity", entity.New().Set("file", file).Set("thing", thing).Set("schema", utils.Must(app.SchemaBuilder().Schema("role"))))
		c.Local("reader", io.Reader(file))
		c.Local("function", os.ReadFile)
		c.Local("channel", make(chan *os.File, 1))
		c.Local("thing", thing)
	})
	status, body := postForm(t, server, "/api/walk")
	require.Equal(t, http.StatusOK, status, body)
	response, err := server.Test(httptest.NewRequest(http.MethodPost, "/api/walk", strings.NewReader(`{"a": {"b": [{}]}}`)), 60000)
	require.NoError(t, err)
	response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)

	require.NoError(t, app.Config().Hooks.PreUserRegister[0](t.Context(), &fs.RegistrationInput{Profile: map[string]any{"thing": thing}}))
	require.NoError(t, plugin.RunJob(t.Context(), "job"))

	for place, names := range collected {
		slices.Sort(names)
		names = slices.Compact(names)
		// What an app puts into the request or into a record itself is only data.
		if ownData.MatchString(place) && !strings.HasSuffix(place, "Local(user)") && !strings.HasSuffix(place, "Local(file)") {
			assertOnlyKnownFunctions(t, place, names)
			continue
		}

		allowed, ok := reachable[kindOf(place)]
		if !assert.True(t, ok, "%s is not in the list: %s", place, names) {
			continue
		}
		for _, name := range names {
			assert.Contains(t, strings.Fields(allowed), name, "%s has a name that is not in the list", place)
		}
	}
	for _, place := range []string{
		"config", "init", "init.resources", "context", "request", "job", "input", "db", "builder", "execResult", "entity", "logger",
		"files", "mailer", "option", "schema", "schema.fields[]", "predicates[]", "request.User()", "request.User().roles[]",
		"request.Files()[]", "request.Payload()", "request.Resource()", "request.Result()", "request.Logger()", "request.Local(thing)",
	} {
		assert.NotEmpty(t, collected[place], "the plugin did not get %s", place)
	}
}

// assertOnlyKnownFunctions fails if a place has functions that are not the ones of an
// object in the list.
func assertOnlyKnownFunctions(t *testing.T, place string, names []string) {
	t.Helper()
	functions := []string{}
	for _, name := range names {
		if strings.HasSuffix(name, "()") {
			functions = append(functions, name)
		}
	}
	if len(functions) == 0 {
		return
	}

	for _, kind := range []string{"entity", "request", "context", "logger", "init.resources", "channel"} {
		if !slices.ContainsFunc(functions, func(name string) bool { return !slices.Contains(strings.Fields(reachable[kind]), name) }) {
			return
		}
	}
	t.Errorf("%s has functions that are not in the list: %s", place, functions)
}

func newObjectsPlugin(t *testing.T, restrict bool, script string, collect func(string)) (*fastschema.App, *plugins.Plugin) {
	t.Helper()
	app, _ := newAccessPlugin(t, &fs.Config{PluginConfig: &fs.PluginConfig{RestrictFiles: restrict, Mail: true}}, script)
	plugin, err := plugins.NewPlugin(app, "data/plugins/test-plugin", func(rt *qjs.Runtime, _ bool) error {
		rt.Context().SetFunc("$collect", func(this *qjs.This) (*qjs.Value, error) {
			collect(this.Args()[0].String())
			return nil, nil
		})
		return nil
	}, nil)
	require.NoError(t, err)
	require.NoError(t, plugin.Config())
	require.NoError(t, plugin.Init())
	require.NoError(t, app.Resources().Init())

	return app, plugin
}

func newObjectsServer(t *testing.T, app *fastschema.App, prepare func(c fs.Context)) *restfulresolver.Server {
	t.Helper()
	resources := app.Resources()
	resources.Hooks = func() *fs.Hooks { return app.Config().Hooks }
	resources.Middlewares = append(resources.Middlewares, func(c fs.Context) error {
		if prepare != nil {
			prepare(c)
		}
		return c.Next()
	})

	return restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources, Logger: app.Logger(),
	}).Server()
}

func postForm(t *testing.T, server *restfulresolver.Server, path string) (int, string) {
	t.Helper()
	form := &bytes.Buffer{}
	writer := multipart.NewWriter(form)
	utils.Must(utils.Must(writer.CreateFormFile("file", "a.txt")).Write([]byte("hello")))
	require.NoError(t, writer.Close())
	request := httptest.NewRequest(http.MethodPost, path, form)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	response, err := server.Test(request, int(time.Minute.Milliseconds()))
	require.NoError(t, err)
	defer response.Body.Close()

	return response.StatusCode, string(utils.Must(io.ReadAll(response.Body)))
}
