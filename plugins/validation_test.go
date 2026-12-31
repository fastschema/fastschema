package plugins_test

import (
	"net/http/httptest"
	"testing"

	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
)

const pluginBrokenRules = `
const Init = (plugin) => {
	plugin.resources
		.Find('api')
		.Group('plugin')
		.Add(create, { get: '/create', public: true })
		.Add(createAsync, { get: '/async', public: true })
		.Add(build, { get: '/build', public: true })
		.Add(update, { get: '/update', public: true })
		.Add(inTx, { get: '/tx', public: true })
		.Add(handled, { get: '/handled', public: true })
		.Add(other, { get: '/other', public: true })
		.Add(remember, { get: '/remember', public: true })
		.Add(again, { get: '/again', public: true });
};

const data = { name: 'x', description: 'too long' };
const create = (ctx) => $db().Create(ctx, 'role', data);
const createAsync = async (ctx) => create(ctx);
const build = (ctx) => $db().Builder('role').Create(ctx, data);
const update = (ctx) => $db().Builder('role').Where({ name: 'User' }).Update(ctx, data);
const inTx = (ctx) => {
	const tx = $db().Tx(ctx);
	try {
		return tx.Create(ctx, 'role', data);
	} finally {
		tx.Rollback();
	}
};
const handled = (ctx) => {
	try {
		return create(ctx);
	} catch (e) {
		return { caught: e.message };
	}
};
const other = (ctx) => {
	handled(ctx);
	throw new Error('something else');
};

let last = '';
const remember = (ctx) => (last = handled(ctx).caught);
const again = (ctx) => {
	throw new Error(last);
};

export default { Init, create, createAsync, build, update, inTx, handled, other, remember, again };
`

func TestPluginBrokenRules(t *testing.T) {
	app, plugin, _ := createPlugin(t, pluginBrokenRules, nil)
	assert.NoError(t, plugin.Init())
	maxLength := 3
	utils.Must(app.DB().Model("role")).Schema().Field("description").Validation = &schema.FieldValidation{MaxLength: &maxLength}
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: app.Resources(),
		Logger:          logger.CreateMockLogger(true),
	}).Server()

	const invalid = `"data":{"fields":[{"field":"description","rule":"max_length"`
	for _, test := range []struct {
		path   string
		status int
		body   string
	}{
		{"create", 422, invalid},
		{"async", 422, invalid},
		{"build", 422, invalid},
		{"update", 422, invalid},
		{"tx", 422, invalid},
		{"handled", 200, "[VALIDATION_FAILED] Description must have at most 3 characters"},
		{"other", 500, "something else"},
		{"remember", 200, "[VALIDATION_FAILED] Description must have at most 3 characters"},
		// The database refused nothing in this call.
		{"again", 500, "Description must have at most 3 characters"},
	} {
		resp := utils.Must(server.Test(httptest.NewRequest("GET", "/api/plugin/"+test.path, nil), 10000))
		body := utils.Must(utils.ReadCloserToString(resp.Body))
		assert.Equal(t, test.status, resp.StatusCode, "%s: %s", test.path, body)
		assert.Contains(t, body, test.body, test.path)
	}
}
