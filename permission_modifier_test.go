package fastschema_test

import (
	"strings"
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The modifier of a permission is stored but never evaluated, so the permission
// allows more than its author expects.
func TestPermissionModifierWarning(t *testing.T) {
	log := logger.CreateMockLogger(true)
	app, err := fastschema.New(&fs.Config{
		Dir: t.TempDir(), HideResourcesInfo: true, Logger: log,
		RolePermissionSettings: &fs.RolePermissionSettingsConfig{Roles: []*fs.RoleConfig{{
			Name: "User",
			Permissions: []*fs.Permission{
				{Resource: "api.content.blog.list", Value: "allow", Modifier: "false"},
				{Resource: "api.content.blog.detail", Value: "allow"},
			},
		}}},
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, app.Shutdown()) })
	_, err = db.Create[*fs.Role](t.Context(), app.DB(), fs.Map{"name": "User"})
	require.NoError(t, err)
	require.NoError(t, app.UpdateCache(t.Context()))
	require.NoError(t, app.UpdateCache(t.Context()))

	warnings := []string{}
	for _, message := range log.Messages {
		if strings.Contains(message.String(), "modifier") {
			warnings = append(warnings, message.String())
		}
	}
	// Once, although the permissions are loaded for each change of a role.
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "User")
	assert.Contains(t, warnings[0], "api.content.blog.list")
}
