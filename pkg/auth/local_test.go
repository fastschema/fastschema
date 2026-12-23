package auth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/logger"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
)

func TestNewLocalAuthProviderMethods(t *testing.T) {
	localAuthProvider := createLocalAuthProvider(&testAppConfig{
		activation: "manual",
	})

	assert.Equal(t, "local", localAuthProvider.Name())

	user := utils.Must(localAuthProvider.Callback(nil))
	assert.Nil(t, user)

	res := utils.Must(localAuthProvider.Login(nil))
	assert.Nil(t, res)
}

func createServer(t *testing.T, resource *fs.Resource) *restfulresolver.Server {
	resources := fs.NewResourcesManager()
	resources.Add(resource)
	assert.NoError(t, resources.Init())
	server := restfulresolver.NewRestfulResolver(&restfulresolver.ResolverConfig{
		ResourceManager: resources,
		Logger:          logger.CreateMockLogger(true),
	}).Server()

	return server
}

func TestLocalAuthLogin(t *testing.T) {
	config := &testAppConfig{activation: "manual", createData: true}
	provider := createLocalAuthProvider(config)

	loginHandler := func(c fs.Context, payload *auth.LoginData) (*fs.User, error) {
		return provider.LocalLogin(c, payload)
	}
	server := createServer(t, fs.Post("/user/login", loginHandler, &fs.Meta{Public: true}))

	// Case 1: No login data
	req := httptest.NewRequest("POST", "/user/login", nil)
	resp, _ := server.Test(req)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 400, resp.StatusCode)

	// Case 2: Empty login data
	// Case 1: Login User not found
	req = httptest.NewRequest("POST", "/user/login", bytes.NewReader([]byte(`{}`)))
	resp, _ = server.Test(req)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 422, resp.StatusCode)
	assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), `Invalid login or password`)

	// Case 1: Login User not found
	req = httptest.NewRequest("POST", "/user/login", bytes.NewReader([]byte(`{"login": "user", "password": "user"}`)))
	resp, _ = server.Test(req)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 422, resp.StatusCode)
	assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), `Invalid login or password`)

	// Case 2: Login User is not active
	req = httptest.NewRequest("POST", "/user/login", bytes.NewReader([]byte(`{"login": "user01", "password": "user01"}`)))
	resp, _ = server.Test(req)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 401, resp.StatusCode)
	assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), `User is inactive`)

	// Case 3: Login Invalid password
	req = httptest.NewRequest("POST", "/user/login", bytes.NewReader([]byte(`{"login": "user02", "password": "123"}`)))
	resp, _ = server.Test(req)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 422, resp.StatusCode)
	assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), `Invalid login or password`)

	// Case 4: Login Success
	req = httptest.NewRequest("POST", "/user/login", bytes.NewReader([]byte(`{"login": "user02", "password": "user02"}`)))
	resp, _ = server.Test(req)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	assert.Equal(t, 200, resp.StatusCode)
	type UserResponse struct {
		Data *fs.User `json:"data"`
	}
	userResponse := UserResponse{}
	assert.NoError(t, json.Unmarshal([]byte(utils.Must(utils.ReadCloserToString(resp.Body))), &userResponse))
	assert.NotEmpty(t, userResponse.Data.ID)
	assert.Equal(t, "user02", userResponse.Data.Username)

	// Case 5: Error checking user
	{
		assert.NoError(t, config.db.Close())
		req = httptest.NewRequest(
			"POST", "/user/login",
			bytes.NewReader([]byte(`{"login": "user02", "password": "user02"}`)),
		)
		resp, _ = server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 500, resp.StatusCode)
	}
}

func TestLocalAuthRegister(t *testing.T) {
	config := &testAppConfig{activation: "manual", createData: true}
	provider := createLocalAuthProvider(config)
	server := createServer(t, fs.Post("/user/register", provider.Register, &fs.Meta{Public: true}))

	// Case 1: The request body is empty
	{
		req := httptest.NewRequest("POST", "/user/register", nil)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 400, resp.StatusCode)
	}

	// Case 2: The request body is invalid
	{
		req := httptest.NewRequest("POST", "/user/register", bytes.NewReader([]byte(`{}`)))
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 422, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), auth.MSG_INVALID_REGISTRATION)
	}

	validData := []byte(`{
		"username": "user03",
		"email": "user03@local.ltd",
		"provider": "local",
		"password": "user03",
		"password_confirmation": "user03",
		"first_name": "User",
		"last_name": "Three"
	}`)

	// Case 3: With manual activation, an unusable app key must not fail
	// registration: no activation email is built, so token encryption is never
	// exercised and the user is created normally.
	{
		config.key = "invalid"
		brokenKeyData := []byte(`{
			"username": "user03b",
			"email": "user03b@local.ltd",
			"provider": "local",
			"password": "user03b",
			"password_confirmation": "user03b"
		}`)
		req := httptest.NewRequest("POST", "/user/register", bytes.NewReader(brokenKeyData))
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 200, resp.StatusCode)
		config.key = testKey
	}

	// Case 4: The request body is valid
	{
		req := httptest.NewRequest("POST", "/user/register", bytes.NewReader(validData))
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 200, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), `{"activation":"manual"}`)
	}
}

func TestLocalAuthRegisterEmailActivation(t *testing.T) {
	mailer := &MockMailer{}
	config := &testAppConfig{activation: "email", createData: true, mailer: mailer}
	provider := createLocalAuthProvider(config)
	server := createServer(t, fs.Post("/user/register", provider.Register, &fs.Meta{Public: true}))

	// Case 1: A mail-build failure (unusable app key) must not roll back the
	// user. Registration succeeds, the user is persisted, and no mail is sent.
	{
		config.key = "invalid"
		data := []byte(`{
			"username": "mailfail",
			"email": "mailfail@local.ltd",
			"provider": "local",
			"password": "secret",
			"password_confirmation": "secret"
		}`)
		req := httptest.NewRequest("POST", "/user/register", bytes.NewReader(data))
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 200, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), `{"activation":"email"}`)
		config.key = testKey

		count := utils.Must(db.Builder[*fs.User](config.db).
			Where(db.EQ("email", "mailfail@local.ltd")).
			Count(context.Background()))
		assert.Equal(t, 1, count)
		assert.Empty(t, mailer.GetSentMails())
	}

	// Case 2: Happy path builds and sends the activation email.
	{
		data := []byte(`{
			"username": "mailok",
			"email": "mailok@local.ltd",
			"provider": "local",
			"password": "secret",
			"password_confirmation": "secret"
		}`)
		req := httptest.NewRequest("POST", "/user/register", bytes.NewReader(data))
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 200, resp.StatusCode)

		// SendConfirmationEmail runs in a goroutine; wait for it to fire.
		assert.Eventually(t, func() bool {
			return len(mailer.GetSentMails()) == 1
		}, 2*time.Second, 10*time.Millisecond)
	}
}

func TestLocalAuthActivation(t *testing.T) {
	config := &testAppConfig{activation: "manual", createData: true}
	provider := createLocalAuthProvider(config)
	server := createServer(t, fs.Post("/user/activate", provider.Activate, &fs.Meta{Public: true}))

	// Case 1: Invalid token
	{
		req := httptest.NewRequest("POST", "/user/activate", bytes.NewReader([]byte("{}")))
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 400, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), auth.MSG_INVALID_TOKEN)
	}

	// Case 2: Success
	token := utils.Must(utils.CreatePurposeToken(config.user01ID, utils.TokenPurposeActivation, config.key))
	{
		req := httptest.NewRequest("POST", "/user/activate?token="+token, bytes.NewReader([]byte(`{"token": "`+token+`"}`)))
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 200, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), `{"activation":"activated"}`)
	}

	// Case 3: User already activated
	{
		req := httptest.NewRequest("POST", "/user/activate", bytes.NewReader([]byte(`{"token": "`+token+`"}`)))
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 400, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), auth.MSG_USER_ALREADY_ACTIVE)
	}

	// Case 4: Update status failed
	{
		assert.NoError(t, config.db.Close())
		req := httptest.NewRequest("POST", "/user/activate", bytes.NewReader([]byte(`{"token": "`+token+`"}`)))
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 500, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), auth.MSG_CHECKING_USER_ERROR)
	}
}

func TestLocalAuthSendActivationLink(t *testing.T) {
	// Case 1: Invalid activation method
	{
		provider := createLocalAuthProvider(&testAppConfig{activation: "manual", createData: true})
		server := createServer(t, fs.Post(
			"/user/activate/send",
			provider.SendActivationLink,
			&fs.Meta{Public: true},
		))
		req := httptest.NewRequest(
			"POST", "/user/activate/send",
			bytes.NewReader([]byte(`{"token": "123"}`)),
		)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 400, resp.StatusCode)
	}

	config := &testAppConfig{activation: "email", createData: true}
	provider := createLocalAuthProvider(config)
	server := createServer(t, fs.Post(
		"/user/activate/send",
		provider.SendActivationLink,
		&fs.Meta{Public: true},
	))

	// Case 2: Invalid token
	{
		req := httptest.NewRequest(
			"POST", "/user/activate/send",
			bytes.NewReader([]byte(`{"token": "123"}`)),
		)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 400, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), auth.MSG_INVALID_TOKEN)
	}

	// Case 3: Token user is not found
	{
		expiredTime := time.Now().Add(-time.Hour * 48)
		nonExistentUserID := uuid.MustParse("00000000-0000-0000-0000-000000999999")
		token := utils.Must(utils.CreatePurposeToken(nonExistentUserID, utils.TokenPurposeActivation, config.key, expiredTime))
		req := httptest.NewRequest(
			"POST", "/user/activate/send",
			bytes.NewReader([]byte(`{"token": "`+token+`"}`)),
		)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 400, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), auth.MSG_INVALID_TOKEN)
	}

	// Case 4: Success
	{
		expiredTime := time.Now().Add(-time.Hour * 48)
		token := utils.Must(utils.CreatePurposeToken(config.user01ID, utils.TokenPurposeActivation, config.key, expiredTime))
		req := httptest.NewRequest(
			"POST", "/user/activate/send",
			bytes.NewReader([]byte(`{"token": "`+token+`"}`)),
		)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 200, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), `{"activation":"email"}`)
	}
}

func TestLocalAuthRecover(t *testing.T) {
	mailer := &MockMailer{}
	config := &testAppConfig{activation: "manual", createData: true, mailer: mailer}
	provider := createLocalAuthProvider(config)
	server := createServer(t, fs.Post(
		"/user/recover",
		provider.Recover,
		&fs.Meta{Public: true},
	))

	// Case 1: Invalid email
	{
		req := httptest.NewRequest(
			"POST", "/user/recover",
			bytes.NewReader([]byte(`{"email": ""}`)),
		)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 422, resp.StatusCode)
	}

	// Case 2: Email not found
	{
		req := httptest.NewRequest(
			"POST", "/user/recover",
			bytes.NewReader([]byte(`{"email": "notfound@site.local"}`)),
		)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 200, resp.StatusCode)
	}

	// Case 3: Create confirmation email failed
	{
		config.key = "invalid"
		req := httptest.NewRequest(
			"POST", "/user/recover",
			bytes.NewReader([]byte(`{"email": "user01@site.local"}`)),
		)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 400, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), auth.MSG_CREATEP_RECOVERY_MAIL_ERROR)
		config.key = testKey
	}

	// Case 4: Success
	{
		req := httptest.NewRequest(
			"POST", "/user/recover",
			bytes.NewReader([]byte(`{"email": "user01@site.local"}`)),
		)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 200, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), `"activation":"sent"`)
	}

	// Case 4: Check user failed
	{
		assert.NoError(t, config.db.Close())
		req := httptest.NewRequest(
			"POST", "/user/recover",
			bytes.NewReader([]byte(`{"email": "user01@site.local"}`)),
		)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 500, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), auth.MSG_CHECKING_USER_ERROR)
	}
}

func TestLocalAuthRecoverCheck(t *testing.T) {
	mailer := &MockMailer{}
	config := &testAppConfig{activation: "manual", createData: true, mailer: mailer}
	provider := createLocalAuthProvider(config)
	server := createServer(t, fs.Post(
		"/user/recover/check",
		provider.RecoverCheck,
		&fs.Meta{Public: true},
	))

	// Case 1: Invalid token
	{
		req := httptest.NewRequest(
			"POST", "/user/recover/check",
			bytes.NewReader([]byte(`{"token": "123"}`)),
		)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 400, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), auth.MSG_INVALID_TOKEN)
	}

	// Case 2: Success
	{
		token := utils.Must(utils.CreatePurposeToken(config.user01ID, utils.TokenPurposeRecovery, config.key))
		req := httptest.NewRequest(
			"POST", "/user/recover/check",
			bytes.NewReader([]byte(`{"token": "`+token+`"}`)),
		)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 200, resp.StatusCode)
	}
}

func TestLocalAuthResetPassword(t *testing.T) {
	mailer := &MockMailer{}
	config := &testAppConfig{activation: "manual", createData: true, mailer: mailer}
	provider := createLocalAuthProvider(config)
	server := createServer(t, fs.Post(
		"/user/recover/reset",
		provider.ResetPassword,
		&fs.Meta{Public: true},
	))

	// Case 1: Invalid token
	{
		req := httptest.NewRequest(
			"POST", "/user/recover/reset",
			bytes.NewReader([]byte(`{"token": "123"}`)),
		)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 400, resp.StatusCode)
	}

	// Case 2: Invalid password (not match)
	{
		token := utils.Must(utils.CreatePurposeToken(config.user01ID, utils.TokenPurposeRecovery, config.key))
		req := httptest.NewRequest(
			"POST", "/user/recover/reset",
			bytes.NewReader([]byte(`{"token": "`+token+`", "password": "123", "password_confirmation": "1234"}`)),
		)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 422, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), auth.MSG_INVALID_PASSWORD)
	}

	// Case 3: Success
	{
		token := utils.Must(utils.CreatePurposeToken(config.user01ID, utils.TokenPurposeRecovery, config.key))
		req := httptest.NewRequest(
			"POST", "/user/recover/reset",
			bytes.NewReader([]byte(`{"token": "`+token+`", "password": "123", "password_confirmation": "123"}`)),
		)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 200, resp.StatusCode)
	}

	// Case 4: Update password failed
	{
		token := utils.Must(utils.CreatePurposeToken(config.user01ID, utils.TokenPurposeRecovery, config.key))
		assert.NoError(t, config.db.Close())
		req := httptest.NewRequest(
			"POST", "/user/recover/reset",
			bytes.NewReader([]byte(`{"token": "`+token+`", "password": "123", "password_confirmation": "123"}`)),
		)
		resp, _ := server.Test(req)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		assert.Equal(t, 500, resp.StatusCode)
		assert.Contains(t, utils.Must(utils.ReadCloserToString(resp.Body)), auth.MSG_USER_SAVE_ERROR)
	}
}

func TestLocalAuthEmailTokens(t *testing.T) {
	config := &testAppConfig{activation: "email", createData: true, mailer: &MockMailer{}}
	provider := createLocalAuthProvider(config)
	servers := map[string]*restfulresolver.Server{
		"activate": createServer(t, fs.Post("/activate", provider.Activate, &fs.Meta{Public: true})),
		"send":     createServer(t, fs.Post("/send", provider.SendActivationLink, &fs.Meta{Public: true})),
		"check":    createServer(t, fs.Post("/check", provider.RecoverCheck, &fs.Meta{Public: true})),
		"reset":    createServer(t, fs.Post("/reset", provider.ResetPassword, &fs.Meta{Public: true})),
	}
	call := func(name, token string) int {
		body := `{"token": "` + token + `", "password": "123", "password_confirmation": "123"}`
		req := httptest.NewRequest("POST", "/"+name, bytes.NewReader([]byte(body)))
		resp := utils.Must(servers[name].Test(req, 10000))
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		return resp.StatusCode
	}
	tokenFrom := func(create func(*auth.LocalProvider, *fs.User) (*fs.Mail, error)) string {
		mail := utils.Must(create(provider, &fs.User{ID: config.user01ID, Email: "user01@site.local"}))
		return regexp.MustCompile(`token=([0-9a-f]+)`).FindStringSubmatch(mail.Body)[1]
	}
	setActive := func(active bool) {
		_, err := db.Builder[*fs.User](config.db).
			Where(db.EQ("id", config.user01ID)).
			Update(context.Background(), fs.Map{"active": active})
		assert.NoError(t, err)
	}

	t.Run("a token only works for its own purpose", func(t *testing.T) {
		recovery, activation := tokenFrom(auth.CreateRecoveryEmail), tokenFrom(auth.CreateActivationEmail)
		assert.Equal(t, 400, call("activate", recovery))
		assert.Equal(t, 400, call("check", activation))
		assert.Equal(t, 400, call("reset", activation))

		past := time.Now().Add(-time.Hour)
		expired := utils.Must(utils.CreatePurposeToken(config.user01ID, utils.TokenPurposeRecovery, config.key, past))
		assert.Equal(t, 400, call("send", expired))
		expired = utils.Must(utils.CreatePurposeToken(config.user01ID, utils.TokenPurposeActivation, config.key, past))
		assert.Equal(t, 200, call("send", expired))
	})

	t.Run("a token without a purpose is rejected", func(t *testing.T) {
		token := utils.Must(utils.CreateConfirmationToken(config.user01ID, config.key))
		for _, name := range []string{"activate", "check", "reset"} {
			assert.Equal(t, 400, call(name, token))
		}
		expired := utils.Must(utils.CreateConfirmationToken(config.user01ID, config.key, time.Now().Add(-time.Hour)))
		assert.Equal(t, 400, call("send", expired))
	})

	t.Run("recovery works once", func(t *testing.T) {
		token := tokenFrom(auth.CreateRecoveryEmail)
		assert.Equal(t, 200, call("check", token))
		assert.Equal(t, 200, call("check", token))
		assert.Equal(t, 200, call("reset", token))
		// Logging out from all devices removes the sessions of the user.
		_, err := db.Builder[*fs.Session](config.db).
			Where(db.EQ("user_id", config.user01ID)).
			Delete(context.Background())
		assert.NoError(t, err)
		assert.Equal(t, 400, call("check", token))
		assert.Equal(t, 400, call("reset", token))
		assert.Equal(t, 400, call("reset", strings.ToUpper(token)))
	})

	t.Run("activation works once", func(t *testing.T) {
		setActive(false)
		token := tokenFrom(auth.CreateActivationEmail)
		assert.Equal(t, 200, call("activate", token))
		setActive(false)
		assert.Equal(t, 400, call("activate", token))
	})

	t.Run("concurrent resets", func(t *testing.T) {
		token := tokenFrom(auth.CreateRecoveryEmail)
		var succeeded atomic.Int32
		var wg sync.WaitGroup
		for range 5 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if call("reset", token) == 200 {
					succeeded.Add(1)
				}
			}()
		}
		wg.Wait()
		assert.LessOrEqual(t, succeeded.Load(), int32(1))
	})
}
