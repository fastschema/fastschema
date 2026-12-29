package plugins_test

import (
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const pluginSetBlock = `
const change = (username, password) => {
	$db().Builder('user').Where({ username }).Update($context(), { $set: { password } });
};
export default { change };
`

func TestPluginSetBlockRunsSetters(t *testing.T) {
	app, plugin, _ := createPlugin(t, pluginSetBlock, nil)
	utils.Must(db.Create[*fs.User](t.Context(), app.DB(), entity.New().
		Set("username", "plugin-user").Set("email", "plugin@example.com").
		Set("password", "old").Set("provider", "local")))
	_, err := plugin.InvokeJsFunc("change", "plugin-user", "new password")
	require.NoError(t, err)

	rows := utils.Must(app.DB().Query(t.Context(), "SELECT password FROM users WHERE username = 'plugin-user'"))
	require.Len(t, rows, 1)
	assert.NoError(t, utils.CheckHash("new password", rows[0].GetString("password")))
}
