package plugins_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// relationsPlugin gives lists of related records back to the app.
const relationsPlugin = `
const lines = [];
const line = (name, run) => { try { lines.push(name + ': ' + JSON.stringify(run())); } catch (e) { lines.push(name + ': ' + String(e).split('\n')[0]); } };
const again = (c, schema, data) => { if (schema.name === 'role' && data.Get('description') === 'again') data.Set('users', data.Get('users')); };
const againUpdate = (c, schema, predicates, data) => again(c, schema, data);
const Config = config => { config.OnPreDBCreate(again); config.OnPreDBUpdate(againUpdate); };
const all = c => {
	const db = $db(), e = c.Payload(), users = e.Get('users');
	lines.length = 0;
	const usersOf = name => db.Builder('role').Where({ name }).Select(['name', 'users']).Only(c).Get('users').map(user => user.Get('username')).sort();
	const create = (name, value) => { db.Create(c, 'role', { name, ...value }); return usersOf(name); };
	const update = (name, value) => { db.Create(c, 'role', { name }); db.Builder('role').Where({ name }).Update(c, value); return usersOf(name); };
	line('create', () => create('a', { users }));
	line('builder create', () => { db.Builder('role').Create(c, { name: 'b', users }); return usersOf('b'); });
	line('map', () => create('d', { users: e.ToMap().users }));
	line('update', () => update('e', { users }));
	line('$set', () => update('f', { $set: { users } }));
	line('$add', () => update('g', { $add: { users } }));
	line('$clear', () => { create('h', { users }); db.Builder('role').Where({ name: 'h' }).Update(c, { $clear: { users } }); return db.Builder('role').Where({ name: 'h' }).Select(['users']).Only(c).Get('users'); });
	line('record', () => create('i', { users: db.Builder('role').Where({ name: 'a' }).Select(['users']).Only(c).Get('users') }));
	line('records', () => create('j', { users: db.Builder('user').Get(c) }));
	line('set', () => { e.Set('users', e.Get('users')); return create('k', { users: e.Get('users') }); });
	line('set records', () => { e.Set('list', db.Builder('user').Get(c)); return [e.Get('list').length, create('l', { users: e.Get('list') })]; });
	line('local', () => { c.Local('users', users); return create('m', { users: c.Local('users') }); });
	line('hook', () => create('n', { users, description: 'again' }));
	line('hook of update', () => update('o', { users, description: 'again' }));
	line('$or', () => db.Builder('role').Where({ $or: e.Get('or') }).Count(c));
	line('$and', () => db.Builder('role').Where({ $and: e.Get('or') }).Count(c));
	line('empty', () => [e.Get('empty'), db.Builder('role').Where({ name: { $in: e.Get('empty') } }).Count(c)]);
	line('part', () => create('p', { users: users.slice(0, 1) }));
	line('app value', () => { const v = c.Local('app value'); return [v.name, typeof v.many, typeof v.named, v.records.length, v.records[0].Get('name')]; });
	line('app list', () => create('q', { users: c.Local('app value').users }));
	return lines;
};
const same = c => c.Payload().Get('users');
const Init = plugin => { plugin.resources.Find('api').Group('p').Add(all, { post: '/all', public: true }).Add(same, { post: '/same', public: true }); };
export default { Config, Init, again, againUpdate, all, same };
`

type manyErrors []error

func (manyErrors) Error() string { return "many" }

type errorMap map[string]any

func (errorMap) Error() string { return "map" }

func TestRestrictedPluginRelations(t *testing.T) {
	answers := map[bool]string{}
	ids := []uuid.UUID{uuid.MustParse("0197b0c4-0000-7000-8000-000000000001"), uuid.MustParse("0197b0c4-0000-7000-8000-000000000002")}
	users := func() []*entity.Entity {
		return []*entity.Entity{entity.New().Set("id", ids[0]), entity.New().Set("id", ids[1])}
	}
	for _, restrict := range []bool{false, true} {
		app, _ := newObjectsPlugin(t, restrict, relationsPlugin, func(string) {})
		for i, name := range []string{"ann", "bob"} {
			_, err := utils.Must(app.DB().Model("user")).Create(t.Context(),
				entity.New().Set("id", ids[i]).Set("username", name).Set("password", "p").Set("provider", "local"))
			require.NoError(t, err)
		}
		server := newObjectsServer(t, app, func(c fs.Context) {
			c.Local("app value", struct {
				Name    string           `json:"name"`
				Many    manyErrors       `json:"many"`
				Named   errorMap         `json:"named"`
				Records []*entity.Entity `json:"records"`
				Users   []*entity.Entity `json:"users"`
			}{"x", manyErrors{errors.New("a")}, errorMap{"a": 1}, []*entity.Entity{entity.New().Set("name", "r")}, users()})
		})
		for _, path := range []string{"all", "same"} {
			request := httptest.NewRequest(http.MethodPost, "/api/p/"+path, strings.NewReader(
				`{"users":[{"id":"`+ids[0].String()+`"},{"id":"`+ids[1].String()+`"}],"or":[{"name":"a"},{"name":"b"}],"empty":[]}`))
			request.Header.Set("Content-Type", "application/json")
			response, err := server.Test(request, 60000)
			require.NoError(t, err)
			answers[restrict] += response.Status + " " + string(utils.Must(io.ReadAll(response.Body))) + "\n"
			response.Body.Close()
		}

		// The app itself creates and updates, and the hooks write back what they have read.
		roles := utils.Must(app.DB().Model("role"))
		_, err := roles.Create(t.Context(), entity.New().Set("name", "go").Set("description", "again").Set("users", users()))
		require.NoError(t, err)
		_, err = roles.Mutation().Where(db.EQ("name", "go")).Update(t.Context(), entity.New().Set("description", "again").Set("users", users()[:1]))
		require.NoError(t, err)
	}
	t.Log(strings.ReplaceAll(answers[false], `","`, "\n"))
	assert.Equal(t, strings.ReplaceAll(answers[false], `","`, "\n"), strings.ReplaceAll(answers[true], `","`, "\n"))
	for _, name := range []string{"create", "update", "$set", "$add", "record", "records", "hook", "hook of update"} {
		assert.Contains(t, answers[true], `"`+name+`: [\"ann\",\"bob\"]"`)
	}
	assert.Contains(t, answers[true], `"$or: 2"`)
}

// The hooks of an app in Go use what is in the context of a request.
func TestRestrictedPluginQueriesHaveTheContext(t *testing.T) {
	app, _ := newObjectsPlugin(t, true, `
		const all = c => {
			const db = $db(), roles = () => db.Builder('role').Where({ name: 'a' });
			db.Create(c, 'role', { name: 'a' });
			db.Builder('role').Create(c, { name: 'b' });
			roles().Get(c); roles().First(c); roles().Only(c); roles().Count(c);
			roles().Update(c, { description: 'x' });
			db.Query(c, 'SELECT 1', []);
			db.Exec(c, 'UPDATE roles SET rule = ?', ['']);
			const tx = db.Tx(c);
			tx.Create(c, 'role', { name: 'c' });
			tx.Commit();
			roles().Delete(c);
			return 'done';
		};
		const Init = plugin => { plugin.resources.Find('api').Group('p').Add(all, { get: '/all', public: true }); };
		export default { Init, all };
	`, func(string) {})

	seen := map[string]int{}
	check := func(name string, ctx context.Context) error {
		if _, ok := ctx.(fs.Context); !ok {
			return fmt.Errorf("%s has the context %T", name, ctx)
		}
		seen[name]++
		return nil
	}
	app.OnPreDBQuery(func(ctx context.Context, _ *db.QueryOption) error { return check("query", ctx) })
	app.OnPreDBExec(func(ctx context.Context, _ *db.QueryOption) error { return check("exec", ctx) })
	app.OnPreDBCreate(func(ctx context.Context, _ *schema.Schema, _ *entity.Entity) error { return check("create", ctx) })
	app.OnPreDBUpdate(func(ctx context.Context, _ *schema.Schema, _ *[]*db.Predicate, _ *entity.Entity) error {
		return check("update", ctx)
	})
	app.OnPreDBDelete(func(ctx context.Context, _ *schema.Schema, _ *[]*db.Predicate) error { return check("delete", ctx) })

	response, err := newObjectsServer(t, app, nil).Test(httptest.NewRequest(http.MethodGet, "/api/p/all", nil), 20000)
	require.NoError(t, err)
	defer response.Body.Close()
	assert.JSONEq(t, `{"data":"done"}`, string(utils.Must(io.ReadAll(response.Body))))
	assert.GreaterOrEqual(t, seen["query"], 4)
	for _, name := range []string{"exec", "create", "update", "delete"} {
		assert.NotZero(t, seen[name], name)
	}
}

// valueContext has a value for a name that a script can use.
type valueContext struct {
	context.Context
	value any
}

func (c valueContext) Value(key any) any {
	if key == "thing" {
		return c.value
	}

	return c.Context.Value(key)
}

func TestRestrictedJobValues(t *testing.T) {
	file := utils.Must(os.Open(os.DevNull))
	defer file.Close()
	config := &fs.Config{PluginConfig: &fs.PluginConfig{RestrictFiles: true}}
	_, job := newJob(t, config, echoHandler, 10, `
		const run = (context, job) => {
			const thing = context.Value('thing');
			if (thing.name !== 'outer' || job.name !== 'job') throw new Error('no data');
			for (const value of [thing, thing.File, thing.Inner, thing.Write]) {
				if (typeof value === 'function' || value && (value.Open || value.Name || value.Write)) throw new Error('a function of Go');
			}
		};
	`)
	ctx := valueContext{t.Context(), &walkedThing{
		Name: "outer", File: file, Write: func(string) error { return nil }, Inner: t.Context(),
	}}
	require.NoError(t, job.Run(ctx, time.Now(), time.Time{}))
}
