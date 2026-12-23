package auth_test

import (
	"context"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func postJSON(t *testing.T, server *restfulresolver.Server, path, body string) (int, string) {
	t.Helper()
	resp, err := server.Test(httptest.NewRequest("POST", path, strings.NewReader(body)), -1)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	return resp.StatusCode, string(utils.Must(io.ReadAll(resp.Body)))
}

func createTestUser(t *testing.T, client db.Client, username, email, password string) {
	t.Helper()
	_, err := db.Create[*fs.User](context.Background(), client, entity.New().
		Set("username", username).Set("email", email).Set("password", password).
		Set("provider", "local").Set("active", true))
	require.NoError(t, err)
}

func localServer(t *testing.T, provider *auth.LocalProvider) *restfulresolver.Server {
	return createServer(t, fs.NewResourcesManager().Group("local").
		Add(fs.Post("login", func(c fs.Context, data *auth.LoginData) (*fs.User, error) {
			return provider.LocalLogin(c, data)
		}, &fs.Meta{Public: true})).
		Add(fs.Post("register", provider.Register, &fs.Meta{Public: true})).
		Add(fs.Post("recover", provider.Recover, &fs.Meta{Public: true})))
}

func TestLoginDoesNotTellInactiveUsersApart(t *testing.T) {
	server := localServer(t, createLocalAuthProvider(&testAppConfig{activation: "manual", createData: true}))
	unknownStatus, unknown := postJSON(t, server, "/local/login", `{"login":"nobody","password":"wrong"}`)
	inactiveStatus, inactive := postJSON(t, server, "/local/login", `{"login":"user01","password":"wrong"}`)
	assert.Equal(t, unknownStatus, inactiveStatus)
	assert.Equal(t, unknown, inactive)
}

// fastest returns the shortest time of some runs, because other programs can only
// make a run slower.
func fastest(run func()) time.Duration {
	result := time.Hour
	for range 4 {
		start := time.Now()
		run()
		result = min(result, time.Since(start))
	}
	return result
}

func TestUnknownUsersTakeAsLongAsKnownUsers(t *testing.T) {
	config := &testAppConfig{activation: "manual", createData: true, mailer: &MockMailer{}}
	server := localServer(t, createLocalAuthProvider(config))
	// The database needs less than a millisecond, a hash many times more. The
	// limit is low because other programs can slow down one of the measurements.
	hash := fastest(func() { utils.Must(utils.GenerateHash("password")) })

	post := func(path, body string) func() {
		return func() { postJSON(t, server, path, body) }
	}
	_, err := db.Create[*fs.User](context.Background(), config.db, entity.New().
		Set("username", "social").Set("provider", "google").Set("active", true))
	require.NoError(t, err)
	assert.Greater(t, fastest(post("/local/login", `{"login":"nobody","password":"wrong"}`)), hash/5)
	assert.Greater(t, fastest(post("/local/login", `{"login":"social","password":"wrong"}`)), hash/5, "user without a password")

	otp := &auth.OTPProvider{}
	otp.Init(
		func() db.Client { return config.db },
		func() string { return "test" },
		func(...string) fs.Mailer { return config.mailer },
		func() *fs.OTPConfig { return &fs.OTPConfig{Enabled: true} },
	)
	otpServer := createServer(t, fs.Post("/otp", otp.RequestOTP, &fs.Meta{Public: true}))
	assert.Greater(t, fastest(func() { postJSON(t, otpServer, "/otp", `{"email":"nobody@site.local"}`) }), hash/5)
	assert.Greater(t, fastest(func() { postJSON(t, otpServer, "/otp", `{"email":"user01@site.local"}`) }), hash/5, "inactive user")
}

func TestUsernameThatIsTheEmailOfAnotherUser(t *testing.T) {
	config := &testAppConfig{activation: "auto", createData: true}
	server := localServer(t, createLocalAuthProvider(config))
	for i := range 3 {
		email := fmt.Sprintf("owner%d@site.local", i)
		// The other user exists before and after the owner of the email.
		createTestUser(t, config.db, email, fmt.Sprintf("before%d@site.local", i), "other-password")
		createTestUser(t, config.db, fmt.Sprintf("owner%d", i), email, "owner-password")
		status, body := postJSON(t, server, "/local/login", `{"login":"`+email+`","password":"owner-password"}`)
		assert.Equal(t, 200, status, body)
		assert.Contains(t, body, fmt.Sprintf(`"username":"owner%d"`, i))
	}
}

func TestEmailCase(t *testing.T) {
	config := &testAppConfig{activation: "auto", createData: true, mailer: &MockMailer{}}
	server := localServer(t, createLocalAuthProvider(config))

	// Phones like to write the first letter in upper case.
	status, body := postJSON(t, server, "/local/login", `{"login":"User02@site.local","password":"user02"}`)
	assert.Equal(t, 200, status, body)

	createTestUser(t, config.db, "mixed", "Mixed.Case@site.local", "password")
	status, body = postJSON(t, server, "/local/login", `{"login":"Mixed.Case@site.local","password":"password"}`)
	assert.Equal(t, 200, status, body)

	otp := &auth.OTPProvider{}
	mailer := &MockMailer{}
	otp.Init(
		func() db.Client { return config.db },
		func() string { return "test" },
		func(...string) fs.Mailer { return mailer },
		func() *fs.OTPConfig { return &fs.OTPConfig{Enabled: true} },
	)
	otpServer := createServer(t, fs.Post("/otp", otp.RequestOTP, &fs.Meta{Public: true}))
	postJSON(t, otpServer, "/otp", `{"email":" Mixed.Case@site.local "}`)
	assert.Eventually(t, func() bool { return len(mailer.GetSentMails()) == 1 }, 5*time.Second, 10*time.Millisecond)

	// The same mailbox must not get a second account.
	status, body = postJSON(t, server, "/local/register",
		`{"email":"USER02@site.local","password":"secret","password_confirmation":"secret"}`)
	assert.Equal(t, 400, status, body)
}

func TestRegisterUsername(t *testing.T) {
	config := &testAppConfig{activation: "auto", createData: true}
	server := localServer(t, createLocalAuthProvider(config))
	register := func(username, email string) (int, string) {
		return postJSON(t, server, "/local/register", fmt.Sprintf(
			`{"username":%q,"email":%q,"password":"secret","password_confirmation":"secret"}`, username, email))
	}

	status, body := register("user02", "new@site.local")
	assert.Equal(t, 400, status, body)
	assert.Contains(t, body, auth.MSG_USERNAME_NOT_AVAILABLE)

	// A login is trimmed, so the username has to be as well.
	status, body = register(" padded ", "padded@site.local")
	assert.Equal(t, 200, status, body)
	status, body = postJSON(t, server, "/local/login", `{"login":" padded ","password":"secret"}`)
	assert.Equal(t, 200, status, body)
}
