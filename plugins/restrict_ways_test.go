package plugins_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// waysPlugin tries what an object of the app could do with a path.
const waysPlugin = `
const attempt = run => { try { run(); return 'done'; } catch (e) { return 'refused'; } };
const save = (schema, path) => attempt(() => schema.SaveToFile(path));
const hook = (c, schema, data) => { if (schema.name === 'role') data.Set('description', save(schema, data.Get('name'))); };
const query = (c, option) => { $collect(save(option.schema, $target)); };
const Config = config => { config.OnPreDBCreate(hook); config.OnPreDBQuery(query); };
const text = bytes => String.fromCharCode(...new Uint8Array(bytes));
const send = (response, path) => { response.SendFile(path); return text(response.Body()); };
const read = c => {
	const path = c.Arg('path'), out = [];
	for (const run of [
		() => send(c.Response(), path),
		() => { c.Context().SendFile(path); return text(c.Context().Response.Body()); },
		() => send(c.Status(200).Response(), path),
		() => { c.User().Schema().SaveToFile(path); return 'written'; },
		() => { c.Local('user').Schema().SaveToFile(path); return 'written'; },
		() => { c.Local('inside').Context.Response().SendFile(path); return 'sent'; },
	]) {
		try { out.push(run()); } catch (e) { out.push('refused'); }
	}
	return out.join();
};
const Init = plugin => { plugin.resources.Find('api').Group('p').Add(read, { get: '/read', public: true }); };
export default { Config, Init, hook, query, read };
`

type contextKey struct{}

func TestRestrictedPluginGetsNoFilesFromObjects(t *testing.T) {
	collected := []string{}
	app, _ := newObjectsPlugin(t, true, strings.ReplaceAll(waysPlugin, "$target", "'data/query.json'"), func(text string) {
		collected = append(collected, text)
	})
	env := filepath.Join(app.Dir(), "data", ".env")
	require.NoError(t, os.WriteFile(env, []byte("SECRET=1"), 0o600))

	target := filepath.ToSlash(filepath.Join(app.Dir(), "data", "new.json"))
	role, err := utils.Must(app.DB().Model("role")).Create(t.Context(), entity.New().Set("name", target))
	require.NoError(t, err)
	require.NotNil(t, role)
	records := utils.Must(app.DB().Query(t.Context(), "SELECT description FROM roles WHERE name = ?", target))
	assert.Equal(t, "refused", records[0].Get("description"))
	assert.NoFileExists(t, target)
	assert.NotEmpty(t, collected)
	assert.NotContains(t, collected, "done")

	server := newObjectsServer(t, app, func(c fs.Context) {
		c.Local("user", &fs.User{ID: uuid.New()})
		c.Local("inside", context.WithValue(c, contextKey{}, 1))
	})
	response, err := server.Test(httptest.NewRequest(http.MethodGet, "/api/p/read?path="+filepath.ToSlash(env), nil), 20000)
	require.NoError(t, err)
	defer response.Body.Close()
	body := string(utils.Must(io.ReadAll(response.Body)))
	assert.JSONEq(t, `{"data":"refused,refused,refused,refused,refused,refused"}`, body)
	assert.Equal(t, "SECRET=1", string(utils.Must(os.ReadFile(env))))
}

// The app writes a file for each schema that is changed, with the name of the schema.
func TestRestrictedPluginSchemaNames(t *testing.T) {
	schemaScript := func(name, field, junction string) string {
		return `const Config = config => config.AddSchemas({ name: '` + name + `', namespace: 'notes', label_field: 'title', fields: [
			{ type: 'string', name: '` + field + `', label: 'Title' },
			{ type: 'relation', name: 'tags', label: 'Tags', relation: { schema: 'tag', field: 'notes', type: 'm2m', junction_table: '` + junction + `' } },
		] }); export default { Config };`
	}
	for _, names := range [][3]string{
		{"../../note", "title", ""}, {`..\\..\\note`, "title", ""}, {"note", "../title", ""}, {"note", "title", "../../links"},
	} {
		script := schemaScript(names[0], names[1], names[2])
		_, plugin := newAccessPlugin(t, &fs.Config{PluginConfig: &fs.PluginConfig{RestrictFiles: true}}, script)
		assert.ErrorContains(t, plugin.Config(), "can not have the characters / and \\", names)
		_, plugin = newAccessPlugin(t, &fs.Config{}, script)
		assert.NoError(t, plugin.Config(), names)
	}

	app, plugin := newAccessPlugin(t, &fs.Config{PluginConfig: &fs.PluginConfig{RestrictFiles: true}}, schemaScript("note", "title", "links"))
	count := len(app.Config().SystemSchemas)
	require.NoError(t, plugin.Config())
	assert.Len(t, app.Config().SystemSchemas, count+1)
}

// samePlugin uses the documented functions of all objects.
const samePlugin = `
// The maps of Go have no order.
const sorted = x => x && typeof x === 'object' && !Array.isArray(x) && !(x instanceof Date) ? Object.fromEntries(Object.entries(x).sort()) : x;
const show = value => JSON.stringify(value, (key, x) => typeof x === 'function' ? undefined : sorted(x));
const lines = [];
const line = (name, run) => { try { lines.push(name + ': ' + show(run())); } catch (e) { lines.push(name + ': ' + String(e).split(/\n|; available/)[0]); } };
const change = (c, schema, data) => { if (schema.name === 'role') data.Set('description', schema.name + ' ' + data.Get('name') + ' ' + schema.fields.length); };
const changed = (c, schema, predicates, data, before, count) => {
	line('hook', () => [schema, predicates, data.ToMap(), before.map(x => x.Get('name')), count]);
	line('hook db', () => $db().Query(c, 'SELECT 1 AS one', []).map(x => x.ToMap()));
};
const Config = config => { config.OnPreDBCreate(change); config.OnPostDBUpdate(changed); };
const all = c => {
	const e = c.Payload(), db = $db();
	lines.length = 0;
	line('user', () => c.User());
	line('local', () => [c.Local('user'), c.Local('none'), c.Value('user')]);
	line('set local', () => { c.Local('x', e); return [c.Local('x').Get('a'), c.Local('x').ToMap()]; });
	line('nested local', () => { c.Local('y', { a: e, b: [e] }); return c.Local('y').b[0].Get('name'); });
	line('args', () => [c.Args(), c.Arg('n'), c.Arg('m', 'd'), c.ArgInt('n'), c.ArgInt('m', 3)]);
	line('ids', () => [c.TraceID(), c.AuthToken()]);
	line('entity', () => [e.ToMap(), e.ToJSON(), e.Get('r').Get('id'), e.Get('l')[0].Get('b'), e.Get('none'), e.Set('s', { k: 1 }).Get('s')]);
	line('set entity', () => { e.Set('self', e.Get('r')); return e.ToJSON(); });
	line('no files', () => c.Files());
	line('create', () => db.Create(c, 'role', { name: 'one' }).Get('description'));
	line('create fails', () => db.Create(c, 'role', { nothing: 1 }));
	line('builder', () => db.Builder('role').Create(c, { name: 'two' }).Get('name'));
	line('invalid', () => db.Builder('nothing'));
	line('tx', () => { const tx = db.Tx(c); tx.Create(c, 'role', { name: 'three' }); tx.Rollback(); return db.Builder('role').Where({ name: 'three' }).Count(c); });
	line('commit', () => { const tx = db.Tx(c); tx.Create(c, 'role', { name: 'four' }); tx.Commit(); return db.Builder('role').Where({ name: 'four' }).Count(c); });
	line('update', () => db.Builder('role').Where({ name: 'one' }).Update(c, { rule: 'true' }).map(x => x.Get('rule')));
	line('get', () => db.Builder('role').Where({ name: { $in: ['one', 'two'] } }).Select(['name']).Limit(5).Offset(0).Get(c).map(x => x.Get('name')).sort());
	line('first', () => db.Builder('role').Where({ name: 'one' }).First(c).Get('name'));
	line('only', () => db.Builder('role').Where({ name: 'one' }).Only(c).Get('name'));
	line('nothing', () => db.Builder('role').Where({ name: 'nothing' }).First(c));
	line('delete', () => db.Builder('role').Where({ name: 'one' }).Delete(c));
	line('query', () => db.Query(c, 'SELECT name FROM roles WHERE name = ?', ['two']).map(x => x.ToMap()));
	line('exec', () => { const r = db.Exec(c, 'UPDATE roles SET rule = ? WHERE name = ?', ['x', 'two']); return [r.RowsAffected(), typeof r.LastInsertId()]; });
	line('background', () => db.Query($context(), 'SELECT 2 AS two', []).map(x => x.ToMap()));
	line('no context', () => db.Query({}, 'SELECT 1', []));
	line('logger', () => { $logger().WithContext({ k: 1 }).Info('a', 1); c.Logger().Infof('%s', 'b'); return typeof $logger().WithContext({}, 1).Error; });
	line('group', () => typeof c.Resource().Group('new').Add);
	return lines;
};
const user = c => c.User();
const payload = c => c.Payload();
const list = c => [c.Payload(), { inner: c.Payload() }];
const copy = c => ({ ...c.Payload(), extra: 1, list: [c.Payload()] });
const local = c => { c.Local('z', { a: c.Payload() }); return c.Local('z'); };
const moved = c => { c.Redirect('/other'); };
const Init = plugin => {
	const group = plugin.resources.Find('api').Group('p');
	for (const [name, run] of Object.entries({ all, user, payload, list, copy, local, moved })) group.Add(run, { post: '/' + name, public: true });
};
export default { Config, Init, change, changed, all, user, payload, list, copy, local, moved };
`

// The setting changes nothing for a plugin that only uses what is documented.
func TestRestrictedPluginObjectsWorkTheSame(t *testing.T) {
	answers := map[bool]map[string]string{}
	for _, restrict := range []bool{false, true} {
		app, _ := newObjectsPlugin(t, restrict, samePlugin, func(string) {})
		server := newObjectsServer(t, app, func(c fs.Context) {
			c.Local("user", &fs.User{
				ID: uuid.MustParse("0197b0c4-0000-7000-8000-000000000001"), Username: "ann", Roles: []*fs.Role{{Name: "r"}}, Files: []*fs.File{},
			})
		})
		answers[restrict] = map[string]string{}
		for _, path := range []string{"all", "user", "payload", "list", "copy", "local", "moved"} {
			request := httptest.NewRequest(http.MethodPost, "/api/p/"+path+"?n=5",
				strings.NewReader(`{"name":"n1","a":[1,2.5],"l":[{"b":2}],"r":{"id":3}}`))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer token")
			response, err := server.Test(request, 60000)
			require.NoError(t, err)
			body := string(utils.Must(io.ReadAll(response.Body)))
			response.Body.Close()
			answers[restrict][path] = response.Status + " " + response.Header.Get("Location") + " " + body
		}
		t.Log(answers[restrict]["all"])
	}

	for path, want := range answers[false] {
		assert.Equal(t, uuidOrTrace.ReplaceAllString(want, "?"), uuidOrTrace.ReplaceAllString(answers[true][path], "?"), path)
	}
}

// resultPlugin works with the result of a route.
const resultPlugin = `
const show = value => JSON.stringify(value, (key, x) => typeof x === 'function' ? undefined : x);
const after = c => {
	const result = c.Result();
	if (result.error) { $collect('error ' + result.error.message.split('\n')[0]); return; }
	$collect(show(result) + result.data.Get('name'));
	c.Result({ data: { changed: result.data, twice: c.Result().data } });
};
const Config = config => config.OnPostResolve(after);
const good = c => c.Payload();
const bad = () => { throw new Error('no'); };
const Init = plugin => plugin.resources.Find('api').Group('p').Add(good, { post: '/good', public: true }).Add(bad, { post: '/bad', public: true });
export default { Config, Init, after, good, bad };
`

func TestRestrictedPluginResult(t *testing.T) {
	collected := []string{}
	app, _ := newObjectsPlugin(t, true, resultPlugin, func(text string) { collected = append(collected, text) })
	server := newObjectsServer(t, app, nil)
	for path, want := range map[string]string{
		"good": `{"data":{"changed":{"name":"n"},"twice":{"name":"n"}}}`, "bad": `{"error":{"code":"500","message":"Error: no"}}`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/p/"+path, strings.NewReader(`{"name":"n"}`))
		response, err := server.Test(request, 20000)
		require.NoError(t, err)
		assert.JSONEq(t, want, string(utils.Must(io.ReadAll(response.Body))))
		response.Body.Close()
	}
	assert.ElementsMatch(t, []string{`{"error":null,"data":{}}n`, "error [500] Error: no"}, collected)
}

var uuidOrTrace = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f-]{27}|\d{4}-\d\d-\d\dT[\d:.]+Z`)
