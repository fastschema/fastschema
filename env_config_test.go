package fastschema_test

import (
	"testing"

	"github.com/fastschema/fastschema"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newEnvApp(t *testing.T, env map[string]string) (*fastschema.App, error) {
	t.Helper()
	clearEnvs(t)
	for name, value := range env {
		t.Setenv(name, value)
	}
	app, err := fastschema.New(&fs.Config{HideResourcesInfo: true, Dir: t.TempDir()})
	if err == nil {
		t.Cleanup(func() { assert.NoError(t, app.Shutdown()) })
	}
	return app, err
}

// Many Linux systems set MAIL to the mailbox of the user.
func TestGenericEnvNamesOfOtherPrograms(t *testing.T) {
	for _, name := range []string{"MAIL", "AUTH", "STORAGE", "AUDIT"} {
		t.Run(name, func(t *testing.T) {
			app, err := newEnvApp(t, map[string]string{name: "/var/spool/mail/user"})
			require.NoError(t, err)
			assert.Nil(t, app.Mailer())
			assert.NotNil(t, app.Disk())
		})
	}
}

func TestPrefixedEnvNamesWin(t *testing.T) {
	app, err := newEnvApp(t, map[string]string{
		"MAIL":               `{"sender_mail":"a@site.local","clients":[{"name":"generic","driver":"smtp","host":"site.local"}]}`,
		"FASTSCHEMA_MAIL":    `{"sender_mail":"a@site.local","clients":[{"name":"prefixed","driver":"smtp","host":"site.local"}]}`,
		"AUTH":               `{"access_token_lifetime":10}`,
		"FASTSCHEMA_AUTH":    `{"access_token_lifetime":20}`,
		"STORAGE":            "invalid json",
		"FASTSCHEMA_STORAGE": `{"default_disk":"public"}`,
	})
	require.NoError(t, err)
	assert.Equal(t, "prefixed", app.Mailer().Name())
	assert.Equal(t, 20, app.Config().AuthConfig.AccessTokenLifetime)
	assert.Equal(t, "public", app.Disk().Name())
}

func TestInvalidEnvNamesTheVariable(t *testing.T) {
	for _, name := range []string{"MAIL", "FASTSCHEMA_MAIL", "AUTH", "FASTSCHEMA_AUTH", "STORAGE", "FASTSCHEMA_STORAGE"} {
		t.Run(name, func(t *testing.T) {
			_, err := newEnvApp(t, map[string]string{name: `{"secret-value`})
			assert.ErrorContains(t, err, name)
			assert.NotContains(t, err.Error(), "secret-value")
		})
	}
	_, err := newEnvApp(t, map[string]string{"FASTSCHEMA_MAIL": "/var/mail/user"})
	assert.ErrorContains(t, err, "FASTSCHEMA_MAIL")
}
