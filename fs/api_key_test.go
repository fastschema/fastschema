package fs_test

import (
	"encoding/json"
	"testing"

	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyConfig(t *testing.T) {
	var none *fs.APIKeyConfig
	assert.Nil(t, none.Clone())
	assert.False(t, none.IsDisabled())
	assert.Equal(t, 365, none.GetMaxLifetime())
	assert.Equal(t, 365, (&fs.APIKeyConfig{MaxLifetime: -1}).GetMaxLifetime())
	assert.Equal(t, 36500, (&fs.APIKeyConfig{MaxLifetime: 1 << 40}).GetMaxLifetime())

	config := &fs.AuthConfig{APIKey: &fs.APIKeyConfig{Disabled: true, MaxLifetime: 30}}
	clone := config.Clone()
	assert.Equal(t, config.APIKey, clone.APIKey)
	clone.APIKey.Disabled = false
	assert.True(t, config.APIKey.IsDisabled())
}

func TestAPIKeyUser(t *testing.T) {
	id, creator, editor := uuid.New(), uuid.New(), &fs.Role{ID: uuid.New(), Name: "Editor"}
	user := fs.NewAPIKeyUser(id, "abc", creator, []*fs.Role{{ID: uuid.New(), Root: true}, editor})
	assert.True(t, user.IsAPIKey())
	assert.False(t, user.IsRoot())
	assert.True(t, user.Active)
	assert.Equal(t, id, user.ID)
	assert.Equal(t, []*fs.Role{editor}, user.Roles)
	assert.Equal(t, []uuid.UUID{editor.ID}, user.RoleIDs)
	assert.Equal(t, creator, user.APIKeyCreatorID())
	assert.NotEmpty(t, user.Username)
	copied := *user
	assert.True(t, copied.IsAPIKey())

	// An account cannot pretend to be a key.
	var none *fs.User
	assert.False(t, none.IsAPIKey())
	data := `{"provider":"api_key","isAPIKeyUser":true,"apiKeyOwner":"` + creator.String() + `"}`
	account := &fs.User{}
	require.NoError(t, json.Unmarshal([]byte(data), account))
	assert.False(t, account.IsAPIKey())
	assert.Equal(t, uuid.Nil, account.APIKeyCreatorID())
	e, err := entity.NewEntityFromJSON(data)
	require.NoError(t, err)
	bound, err := entity.BindEntity[*fs.User](e)
	require.NoError(t, err)
	assert.False(t, bound.IsAPIKey())
}
