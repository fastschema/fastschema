package auth_test

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecoveryMailDoesNotDependOnTheActivation(t *testing.T) {
	for _, activation := range []string{"auto", "manual", "email"} {
		t.Run(activation, func(t *testing.T) {
			mailer := &MockMailer{}
			server := localServer(t, createLocalAuthProvider(&testAppConfig{
				activation: activation, createData: true, mailer: mailer,
			}))
			status, body := postJSON(t, server, "/local/recover", `{"email":"user02@site.local"}`)
			assert.Equal(t, 200, status, body)
			assert.Eventually(t, func() bool { return len(mailer.GetSentMails()) == 1 }, 5*time.Second, 10*time.Millisecond)
		})
	}
}

// The name comes from the person who registers, the mail goes to any address.
func TestMailsEscapeTheNameOfTheUser(t *testing.T) {
	provider := createLocalAuthProvider(&testAppConfig{activation: "email"})
	user := &fs.User{Email: "victim@site.local", FirstName: `<a href="https://evil.example">Click</a> & win`}
	for _, create := range []func(*auth.LocalProvider, *fs.User) (*fs.Mail, error){
		auth.CreateActivationEmail, auth.CreateRecoveryEmail,
	} {
		mail, err := create(provider, user)
		require.NoError(t, err)
		assert.NotContains(t, mail.Body, `<a href="https://evil.example">`)
		assert.Contains(t, mail.Body, `&lt;a href=`)
		assert.Contains(t, mail.Body, `<a href="http://localhost:8080/`)
	}
}

func TestRecoveryLinksSentBeforeAPasswordChange(t *testing.T) {
	config := &testAppConfig{activation: "auto", createData: true}
	provider := createLocalAuthProvider(config)
	server := createServer(t, fs.Post("/reset", provider.ResetPassword, &fs.Meta{Public: true}))
	user, err := db.Builder[*fs.User](config.db).Where(db.EQ("username", "user02")).First(context.Background())
	require.NoError(t, err)

	reset := func() (int, string) {
		link, err := auth.CreateConfirmationURL("http://localhost", testKey, user, utils.TokenPurposeRecovery)
		require.NoError(t, err)
		token := utils.Must(url.Parse(link)).Query().Get("token")
		return postJSON(t, server, "/reset", fmt.Sprintf(
			`{"token":%q,"password":"new","password_confirmation":"new"}`, token))
	}
	changedAt := func(at time.Time) {
		_, err := db.Update[*fs.User](context.Background(), config.db,
			entity.New().Set("tokens_valid_after", at), []*db.Predicate{db.EQ("id", user.ID)})
		require.NoError(t, err)
	}

	changedAt(time.Now().Add(time.Hour)) // after the link was sent
	status, body := reset()
	assert.Equal(t, 400, status, body)
	changedAt(time.Now().Add(-time.Hour))
	status, body = reset()
	assert.Equal(t, 200, status, body)
}
