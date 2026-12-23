package plugins_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
)

const pluginContentEnv = `
const Init = (plugin) => {
	const invalidResource = plugin.resources.Find('invalid')
	if (invalidResource !== null) {
		throw new Error('Expected invalidResource to be null');
	}

	plugin.resources
		.Find('api')
    .Group('plugin')
    .Add(syncResource, { get: '/sync', public: true })
    .Add(syncResourceError, { get: '/sync-error', public: true })
    .Add(asyncResource, { get: '/async', public: true })
    .Add(asyncResourceError, { get: '/async-error', public: true })
    .Add(asyncResourceErrorThrow, { get: '/async-error-throw', public: true })
    .Add(dbquery, { get: '/db', public: true });
};

const syncResource = () => {
	return { message: 'Hello from syncResource' };
}

const syncResourceError = () => {
	throw new Error('This is a test error from syncResourceError');
}

const asyncResource = async () => {
	return new Promise((resolve) => {
		setTimeout(() => {
			resolve({ message: 'Hello from asyncResource' });
		}, 100);
	});
};

const asyncResourceError = async () => {
	return new Promise((_, reject) => {
		setTimeout(() => {
			reject(new Error('This is a test error from asyncResourceError'));
		}, 100);
	});
};

const asyncResourceErrorThrow = async () => {
	throw new Error('This is a test error from asyncResourceErrorThrow');
};

const dbquery = (ctx) => {
	const tx = $db().Tx(ctx);
	const roleUUID = 'a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11';

	// Create role with executing raw SQL
	const createdRole1 = tx.Exec(
		ctx,
		'INSERT INTO roles (id, name) VALUES (?, ?)',
		[roleUUID, 'testrole1'],
	);
	const createdRole1Id = roleUUID;

	// Query role with executing raw SQL
	const queriedRoles = tx.Query(
		ctx,
		'SELECT * FROM roles WHERE id = ?',
		[createdRole1Id],
	);

	// Create builder with invalid schema
	try {
		tx.Builder('invalid_schema').Where({ id: 1 }).Get(ctx);
	} catch (error) {
		console.log('Expected error for invalid schema:', error.message);
	}

	// Invalid where clause
	try {
		tx.Builder('role').Where({ invalid_field: 1 }).Get(ctx);
	} catch (error) {
		console.log('Expected error for invalid where clause:', error.message);
	}	

	// Create role
	const createdRole2 = tx.Create(ctx, 'role', { name: 'testrole2' });

	// Create role with builder
	const createdRole3 = tx.Builder('role').Create(ctx, { name: 'testrole3' });

	// Builder methods
	const builder = tx.Builder('role')
		.Where({
			name: {
				$like: 'testrole%', // name LIKE 'testrole%'
			}
		})
		.Limit(1)
		.Offset(1)
		.Select(['id', 'name', 'created_at']);
	const filteredRoles = builder.Get(ctx);
	const filteredRoleCount = builder.Count(ctx);
	const firstFilteredRole = builder.First(ctx);

	// Query only one role
	const onlyRole = tx.Builder('role').Where({ name: 'testrole2' }).Only(ctx);

	// Update via builder
	tx.Builder('role').Where({ name: 'testrole3' }).Update(ctx, { name: 'updatedrole3' });

	// Delete via builder
	tx.Builder('role').Where({ id: createdRole1Id }).Delete(ctx);

	// Verify update and delete
	const updatedRole3 = tx.Builder('role').Where({ name: 'updatedrole3' }).Only(ctx);
	try {
		tx.Builder('role').Where({ id: createdRole1Id }).Only(ctx);
	} catch (error) {
		console.log('Expected error for deleted role:', error.message);
	}

	// Query role
	const roles = tx.Builder('role').Where({ name: 'testrole2' }).Get(ctx);

	tx.Commit();

	// Another transaction to test rollback
	const tx2 = $db().Tx(ctx);
	const roleToDelete = tx2.Builder('role').Where({ name: 'testrole2' }).Only(ctx);
	tx2.Builder('role').Where({ name: 'testrole2' }).Delete(ctx);
	tx2.Rollback();

	// Verify rollback
	const rolledBackRole = $db().Builder('role').Where({ name: 'testrole2' }).Only(ctx);
	if (rolledBackRole.Get('name') !== roleToDelete.Get('name')) {
		throw new Error('Rollback failed: role was deleted');
	}

	// Create transaction error
	try {
		$db().Close();
		const tx3 = $db().Tx(ctx);
	} catch (error) {
		console.log('Expected error for transaction on closed DB:', error.message);
	}

	return {
		queriedRoles: queriedRoles.map(r => r.ToMap()),
		createdRole2: createdRole2.ToMap(),
		createdRole3: createdRole3.ToMap(),
		filteredRoles: filteredRoles.map(r => r.ToMap()),
		filteredRoleCount,
		firstFilteredRole: firstFilteredRole.ToMap(),
		onlyRole: onlyRole.ToMap(),
		updatedRole3: updatedRole3.ToMap(),
		roles: roles.map(r => r.ToMap()),
	};
}

export default {
	Init,
	syncResource,
	syncResourceError,
	asyncResource,
	asyncResourceError,
	asyncResourceErrorThrow,
	dbquery,
};
`

func TestPluginEnv(t *testing.T) {
	app, plugin, _ := createPlugin(t, pluginContentEnv, nil)
	assert.NoError(t, plugin.Init())

	resources := app.Resources()
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources,
		Logger:          logger.CreateMockLogger(true),
	}).Server()

	type testResource struct {
		name         string
		path         string
		expectStatus int
		expectBody   string
	}

	tests := []testResource{
		{"syncResource", "/api/plugin/sync", 200, "syncResource"},
		{"syncResourceError", "/api/plugin/sync-error", 500, "syncResourceError"},
		{"asyncResource", "/api/plugin/async", 200, "asyncResource"},
		{"asyncResourceError", "/api/plugin/async-error", 500, "asyncResourceError"},
		{"asyncResourceErrorThrow", "/api/plugin/async-error-throw", 500, "asyncResourceErrorThrow"},
	}

	for _, tr := range tests {
		t.Run(tr.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", tr.path, nil)
			resp := utils.Must(server.Test(req))
			defer func() { assert.NoError(t, resp.Body.Close()) }()
			assert.Equal(t, tr.expectStatus, resp.StatusCode)
			assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), tr.expectBody)
		})
	}

	t.Run("dbquery", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/plugin/db", nil)
		resp := utils.Must(server.Test(req))
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 200, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), `"name":"testrole2"`)
	})
}

const pluginPayloadUpdate = `
const Init = (plugin) => {
	plugin.resources
		.Find('api')
		.Group('plugin')
		.Add(updateFromPayload, { post: '/payload', public: true })
		.Add(updateFromNestedPayload, { post: '/nested', public: true })
		.Add(updateFromScript, { post: '/script', public: true });
};

const update = (ctx, data) => {
	$db().Builder('role').Where({ name: 'plugin-role' }).Update(ctx, data);
	return 'updated';
};

const updateFromPayload = (ctx) => update(ctx, ctx.Payload().ToMap());
const updateFromNestedPayload = (ctx) => update(ctx, ctx.Payload().Get('data').ToMap());
const updateFromScript = (ctx) => update(ctx, { $expr: { description: 'UPPER(description)' } });

export default { Init, updateFromPayload, updateFromNestedPayload, updateFromScript };
`

func TestPluginUpdateExpr(t *testing.T) {
	app, plugin, _ := createPlugin(t, pluginPayloadUpdate, nil)
	assert.NoError(t, plugin.Init())
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: app.Resources(),
		Logger:          logger.CreateMockLogger(true),
	}).Server()
	roles := utils.Must(app.DB().Model("role"))
	utils.Must(roles.Create(t.Context(), entity.New().Set("name", "plugin-role").Set("description", "original")))

	tests := []struct {
		name, path, body string
		status           int
		description      string
	}{
		{"plain payload", "payload", `{"description": "changed"}`, 200, "changed"},
		{"payload", "payload", `{"$expr": {"description": "UPPER(description)"}}`, 500, "changed"},
		{"nested payload", "nested", `{"data": {"$expr": {"description": "UPPER(description)"}}}`, 500, "changed"},
		{"written by the plugin", "script", `{}`, 200, "CHANGED"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/api/plugin/"+tt.path, strings.NewReader(tt.body))
			resp := utils.Must(server.Test(req, 10000))
			defer func() { assert.NoError(t, resp.Body.Close()) }()
			assert.Equal(t, tt.status, resp.StatusCode, utils.Must(utils.ReadCloserToString(resp.Body)))
			role := utils.Must(roles.Query(db.EQ("name", "plugin-role")).Only(t.Context()))
			assert.Equal(t, tt.description, role.GetString("description"))
		})
	}
}
