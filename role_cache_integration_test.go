package fastschema_test

import (
	"context"
	"errors"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The content API and the code of an app change roles without the role service.
func TestRoleCacheFollowsTheDatabase(t *testing.T) {
	clearEnvs(t)
	ctx := context.Background()
	app, err := fastschema.New(&fs.Config{HideResourcesInfo: true, Dir: t.TempDir()})
	require.NoError(t, err)
	defer func() { assert.NoError(t, app.Shutdown()) }()

	cached := func(name string) *fs.Role {
		for _, role := range app.Roles() {
			if role.Name == name {
				return role
			}
		}
		return nil
	}
	value := func() string {
		if role := cached("editor"); role != nil && len(role.Permissions) == 1 {
			return role.Permissions[0].Value
		}
		return "none"
	}

	role, err := db.Create[*fs.Role](ctx, app.DB(), entity.New().Set("name", "editor"))
	require.NoError(t, err)
	require.NotNil(t, cached("editor"))

	permission, err := db.Create[*fs.Permission](ctx, app.DB(), entity.New().
		Set("role_id", role.ID).Set("resource", "api.content.blog.list").Set("value", "allow"))
	require.NoError(t, err)
	assert.Equal(t, "allow", value())
	byID := []*db.Predicate{db.EQ("id", permission.ID)}

	_, err = db.Update[*fs.Permission](ctx, app.DB(), entity.New().Set("value", "deny"), byID)
	require.NoError(t, err)
	assert.Equal(t, "deny", value())

	setValue := func(client db.Client, value string) error {
		_, err := db.Update[*fs.Permission](ctx, client, entity.New().Set("value", value), byID)
		return err
	}
	rollback := errors.New("rollback")
	require.ErrorIs(t, db.WithTx(app.DB(), ctx, func(tx db.Client) error {
		require.NoError(t, setValue(tx, "allow"))
		return rollback
	}), rollback)
	assert.Equal(t, "deny", value())
	require.NoError(t, db.WithTx(app.DB(), ctx, func(tx db.Client) error {
		require.NoError(t, setValue(tx, "deny"))
		require.NoError(t, setValue(tx, "allow"))
		assert.Equal(t, "deny", value(), "not committed")
		return nil
	}))
	assert.Equal(t, "allow", value())

	// The app does not start with an invalid rule in the database, and it could
	// not load the other changes either.
	assert.Error(t, setValue(app.DB(), "not valid {{{"))
	_, err = db.Update[*fs.Role](ctx, app.DB(), entity.New().Set("$set", entity.New().Set("rule", "not valid {{{")),
		[]*db.Predicate{db.EQ("id", role.ID)})
	assert.Error(t, err)
	_, err = db.Create[*fs.Role](ctx, app.DB(), entity.New().Set("name", "invalid").Set("rule", "not valid {{{"))
	assert.Error(t, err)
	assert.NoError(t, app.UpdateCache(ctx))

	_, err = db.Delete[*fs.Permission](ctx, app.DB(), byID)
	require.NoError(t, err)
	assert.Equal(t, "none", value())
	_, err = db.Update[*fs.Role](ctx, app.DB(), entity.New().Set("root", true), []*db.Predicate{db.EQ("id", role.ID)})
	require.NoError(t, err)
	assert.True(t, cached("editor").Root)
	_, err = db.Delete[*fs.Role](ctx, app.DB(), []*db.Predicate{db.EQ("id", role.ID)})
	require.NoError(t, err)
	assert.Nil(t, cached("editor"))
}
