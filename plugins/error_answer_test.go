package plugins_test

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/qjs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const errorPlugin = `
class Own extends Error { constructor(message) { super(message); this.name = 'Own'; } }
const plain = () => { throw new Error('plain text'); };
const lines = () => { throw new Error('first line\nsecond line\n    at the office (10:30)'); };
const text = () => { throw 'only a text'; };
const own = () => { throw new Own('own class'); };
const typeError = () => { const value = null; return value.name; };
const later = async () => { await null; throw new Error('rejected later'); };
const again = () => { try { plain(); } catch (e) { throw new Error('caught: ' + e.stack + 'and more'); } };
const result = () => ({ get value() { throw new Error('in result'); } });
const parsed = () => JSON.parse('{bad');
const imported = async () => { await import('/data/plugins/none.js'); };
const noExport = async () => { await import('./part.js'); };
const panics = () => goPanic();
const nested = c => $db().Create(c, 'role', { name: 'forbidden' });

const refuse = (c, s, data) => { if (s.name === 'role' && data.Get('name') === 'forbidden') throw new Error('name is not allowed'); };
const refuseUpdate = (c, s, predicates, data) => { if (data.Get('name') === 'forbidden') throw new Error('name is not allowed'); };
const refuseDelete = (c, s) => { if (s.name === 'role') throw new Error('roles are kept'); };
const refuseQuery = (c, option) => { if (option.schema?.name === 'permission') throw new Error('no permissions today'); };
const refuseRequest = c => { if (c.Arg('refuse')) throw new Error('not now'); };

const Config = config => {
	config.OnPreDBCreate(refuse);
	config.OnPreDBUpdate(refuseUpdate);
	config.OnPreDBDelete(refuseDelete);
	config.OnPreDBQuery(refuseQuery);
	config.OnPreResolve(refuseRequest);
};
const routes = { plain, lines, text, own, typeError, later, again, result, parsed, imported, noExport, panics, nested };
const Init = plugin => {
	const group = plugin.resources.Find('api').Group('plugin');
	for (const name in routes) group.Add(routes[name], { get: '/' + name, public: true });
};
export default { Config, Init, refuse, refuseUpdate, refuseDelete, refuseQuery, refuseRequest, ...routes };
`

// The answer has the message of the plugin. Where it comes from is only in the log.
func TestPluginErrorAnswers(t *testing.T) {
	app, plugin, err := createPlugin(t, errorPlugin, func(rt *qjs.Runtime, _ bool) error {
		rt.Context().SetFunc("goPanic", func(*qjs.This) (*qjs.Value, error) { panic("inner state") })
		return nil
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(app.Dir(), "data", "plugins", "test-plugin", "part.js"),
		[]byte(`import { none } from './plugin.js'; none();`), 0o600))
	require.NoError(t, plugin.Config())
	require.NoError(t, plugin.Init())
	require.NoError(t, app.Resources().Init())
	app.Resources().Middlewares = []fs.Middleware{func(c fs.Context) error {
		c.Local("user", &fs.User{Roles: []*fs.Role{fs.RoleAdmin}, Active: true})
		return c.Next()
	}}
	log := logger.CreateMockLogger(true)
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: app.Resources(), Logger: log,
	}).Server()

	const id = "/api/content/role/a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11"
	_, err = app.DB().Exec(t.Context(), "INSERT INTO roles (id, name) VALUES (?, ?)", strings.TrimPrefix(id, "/api/content/role/"), "kept")
	require.NoError(t, err)

	const internal = "Internal Server Error"
	for _, test := range []struct{ method, path, body, message, detail string }{
		{"GET", "/api/plugin/plain", "", "Error: plain text", "plugin.js:3:"},
		{"GET", "/api/plugin/lines", "", "Error: first line\nsecond line\n    at the office (10:30)", "plugin.js:4:"},
		{"GET", "/api/plugin/text", "", "only a text", "only a text"},
		{"GET", "/api/plugin/own", "", "Own: own class", "plugin.js:6:"},
		{"GET", "/api/plugin/typeError", "", "TypeError: cannot read property 'name' of null", "plugin.js:7:"},
		{"GET", "/api/plugin/later", "", "Error: rejected later", "plugin.js:8:"},
		{"GET", "/api/plugin/again", "", "Error: caught: and more", "plugin.js:3:"},
		{"GET", "/api/plugin/result", "", "[ToGoValue] [JsObjectOrMapToGoMap] Error: in result", "plugin.js:10:"},
		{"GET", "/api/plugin/parsed", "", "SyntaxError: Expected property name or '}' in JSON at position 1 (line 1 column 2)", "plugin.js:11:"},
		{"GET", "/api/plugin/imported", "", internal, "/data/plugins/none.js"},
		{"GET", "/api/plugin/noExport", "", internal, "'none' in module"},
		{"GET", "/api/plugin/panics", "", internal, "inner state"},
		{"GET", "/api/plugin/nested", "", "Error: pre create hook: Error: name is not allowed", "plugin.js:17:"},
		{"POST", "/api/content/role", `{"name":"forbidden"}`, "pre create hook: Error: name is not allowed", "plugin.js:17:"},
		{"PUT", id, `{"name":"forbidden"}`, "Error: name is not allowed", "plugin.js:18:"},
		{"DELETE", id, "", "pre delete hook: Error: roles are kept", "plugin.js:19:"},
		{"GET", "/api/content/permission", "", "pre query hook: Error: no permissions today", "plugin.js:20:"},
		{"GET", "/api/plugin/plain?refuse=1", "", "Error: not now", "plugin.js:21:"},
	} {
		log.Messages = nil
		request := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
		request.Header.Set("Content-Type", "application/json")
		resp, err := server.Test(request)
		require.NoError(t, err)
		var answer struct{ Error *errors.Error }
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&answer))
		require.NoError(t, resp.Body.Close())
		name := test.method + " " + test.path
		if assert.NotNil(t, answer.Error, name) {
			assert.Equal(t, test.message, strings.TrimPrefix(answer.Error.Message, "pre update hook: "), name)
		}
		assert.GreaterOrEqual(t, resp.StatusCode, 400, name)
		assert.NotEmpty(t, resp.Header.Get("X-Request-Id"), name)
		assert.Contains(t, fmt.Sprint(log.All()), test.detail, name)
	}
}

const goErrorPlugin = `
const change = (c, name) => $db().Builder('role').Where({ name }).Update(c, c.Payload().ToMap());
const sql = c => $db().Query(c, 'SELECT hidden FROM nowhere');
const sqlLater = async c => { await null; sql(c); };
const replace = (run, message) => { try { run(); } catch (e) { e.message = message(e); throw e; } };
const sqlReplaced = c => replace(() => sql(c), () => 'own text');
const sqlAdded = c => replace(() => sql(c), e => 'own text: ' + e.message);
const sqlNew = c => { try { sql(c); } catch (e) { throw new Error('own text', { cause: e }); } };
const status = c => change(c, 'none');
const statusReplaced = c => replace(() => status(c), () => 'own text');

const routes = { sql, sqlLater, sqlReplaced, sqlAdded, sqlNew, status, statusReplaced };
const Init = plugin => {
	const group = plugin.resources.Find('api').Group('plugin');
	for (const name in routes) group.Add(routes[name], { post: '/' + name, public: true });
};
export default { Init, ...routes };
`

// A Go error keeps its status on the way through a script, and the text of a database
// stays in the log. The plugin can replace the message.
func TestPluginGoErrorAnswers(t *testing.T) {
	app, plugin, err := createPlugin(t, goErrorPlugin, nil)
	require.NoError(t, err)
	require.NoError(t, plugin.Init())
	log := logger.CreateMockLogger(true)
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: app.Resources(), Logger: log,
	}).Server()

	const internal, refused = "Internal Server Error", "$expr is not allowed in the request body"
	for _, test := range []struct {
		path    string
		status  int
		message string
		detail  string
	}{
		{"sql", 500, internal, "nowhere"},
		{"sqlLater", 500, internal, "nowhere"},
		{"sqlReplaced", 500, "Error: own text", "own text"},
		{"sqlAdded", 500, internal, "own text"},
		{"sqlNew", 500, "Error: own text", "own text"},
		{"status", 400, refused, ""},
		{"statusReplaced", 500, "Error: own text", "own text"},
	} {
		log.Messages = nil
		request := httptest.NewRequest("POST", "/api/plugin/"+test.path, strings.NewReader(`{"$expr":{"name":"UPPER(name)"}}`))
		request.Header.Set("Content-Type", "application/json")
		resp, err := server.Test(request, 10000)
		require.NoError(t, err)
		var answer struct{ Error *errors.Error }
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&answer))
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, test.status, resp.StatusCode, test.path)
		if assert.NotNil(t, answer.Error, test.path) {
			assert.Equal(t, test.message, answer.Error.Message, test.path)
		}
		assert.Contains(t, fmt.Sprint(log.All()), test.detail, test.path)
	}
}
