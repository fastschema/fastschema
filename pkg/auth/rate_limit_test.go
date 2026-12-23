package auth_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/fastschema/fastschema/pkg/restfulresolver"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type brokenRateLimitStore struct{}

func (brokenRateLimitStore) Take(context.Context, string, fs.RateLimitRule) (time.Duration, error) {
	return 0, errors.New("store is down")
}
func (brokenRateLimitStore) Reset(context.Context, string) error { return errors.New("store is down") }

// newRateLimiter creates a rate limiter whose time only passes with sleep.
func newRateLimiter(config fs.RateLimitConfig) (limiter *auth.RateLimiter, sleep func(time.Duration)) {
	now := time.Now()
	if config.Store == nil {
		store := auth.NewMemoryRateLimitStore()
		store.SetNow(func() time.Time { return now })
		config.Store = store
	}
	limiter = auth.NewRateLimiter(func() *fs.RateLimitConfig { return &config })
	return limiter, func(d time.Duration) { now = now.Add(d) }
}

func TestRateLimit(t *testing.T) {
	config := &testAppConfig{activation: "email", createData: true, mailer: &MockMailer{}}
	local := createLocalAuthProvider(config)
	limit := func(rateLimit fs.RateLimitConfig) (sleep func(time.Duration)) {
		limiter, sleep := newRateLimiter(rateLimit)
		local.SetRateLimiter(limiter)
		return sleep
	}
	servers := map[string]*restfulresolver.Server{
		"/login":   createServer(t, fs.Post("login", local.LocalLogin, &fs.Meta{Public: true})),
		"/recover": createServer(t, fs.Post("recover", local.Recover, &fs.Meta{Public: true})),
	}
	post := func(path, body string) (status int, retryAfter string) {
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := servers[path].Test(req, -1)
		require.NoError(t, err)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		return resp.StatusCode, resp.Header.Get("Retry-After")
	}
	login := func(name, password string) int {
		status, _ := post("/login", `{"login":"`+name+`","password":"`+password+`"}`)
		return status
	}
	recoverAccount := func(email string) int {
		status, _ := post("/recover", `{"email":"`+email+`"}`)
		return status
	}

	t.Run("login", func(t *testing.T) {
		sleep := limit(fs.RateLimitConfig{})
		// All ways to write the login count for the same account.
		for _, name := range []string{"user02", "user02@site.local", " user02", "user02", "user02@site.local"} {
			assert.Equal(t, 422, login(name, "wrong"))
		}
		status, retryAfter := post("/login", `{"login":"user02","password":"user02"}`)
		assert.Equal(t, 429, status)
		seconds, err := strconv.Atoi(retryAfter)
		require.NoError(t, err)
		assert.Positive(t, seconds)

		// The account is slowed down, not locked.
		sleep(time.Duration(seconds) * time.Second)
		assert.Equal(t, 200, login("user02", "user02"))
		assert.Equal(t, 422, login("user02", "wrong"), "a login resets the limit")
	})

	t.Run("unknown logins are limited in the same way", func(t *testing.T) {
		limit(fs.RateLimitConfig{})
		for range 5 {
			assert.Equal(t, 422, login("nobody", "wrong"))
		}
		assert.Equal(t, 429, login("NOBODY", "wrong"))
	})

	t.Run("successful logins are not limited", func(t *testing.T) {
		limit(fs.RateLimitConfig{})
		for range 8 {
			assert.Equal(t, 200, login("user02", "user02"))
		}
	})

	t.Run("concurrent logins", func(t *testing.T) {
		limit(fs.RateLimitConfig{})
		var verified atomic.Int32
		var wg sync.WaitGroup
		for range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := local.LocalLogin(newMockContext(), &auth.LoginData{Login: "user02", Password: "wrong"})
				if !errors.Is(err, auth.ERR_TOO_MANY_ATTEMPTS) {
					verified.Add(1)
				}
			}()
		}
		wg.Wait()
		assert.Equal(t, int32(5), verified.Load())
	})

	t.Run("recovery emails", func(t *testing.T) {
		limit(fs.RateLimitConfig{})
		for _, email := range []string{"user02@site.local", "nobody@site.local"} {
			first := recoverAccount(email)
			assert.NotEqual(t, 429, first)
			assert.Equal(t, first, recoverAccount(email))
			assert.Equal(t, first, recoverAccount(email))
			assert.Equal(t, 429, recoverAccount(strings.ToUpper(email[:1])+email[1:]))
		}
	})

	t.Run("change email", func(t *testing.T) {
		limit(fs.RateLimitConfig{})
		change := func(password string) error {
			_, err := local.ChangeEmail(
				&userMockContext{newMockContext(), &fs.User{ID: config.user02ID}},
				&auth.ChangeEmailRequest{CurrentPassword: password, NewEmail: "new@site.local"},
			)
			return err
		}
		for range 5 {
			assert.ErrorContains(t, change("wrong"), auth.MSG_INCORRECT_PASSWORD)
		}
		assert.ErrorContains(t, change("user02"), auth.MSG_TOO_MANY_ATTEMPTS)
	})

	t.Run("IP address", func(t *testing.T) {
		limit(fs.RateLimitConfig{IPAttempts: 4})
		for i := range 4 {
			assert.Equal(t, 422, login("unknown"+strconv.Itoa(i), "wrong"))
		}
		assert.Equal(t, 429, login("user02", "user02"))

		for _, attempts := range []int{0, -1} {
			limit(fs.RateLimitConfig{IPAttempts: attempts})
			for i := range 8 {
				assert.Equal(t, 422, login("unknown"+strconv.Itoa(i), "wrong"))
			}
		}
	})

	t.Run("disabled", func(t *testing.T) {
		limit(fs.RateLimitConfig{Disabled: true, IPAttempts: 1})
		for range 8 {
			assert.Equal(t, 422, login("user02", "wrong"))
		}
	})

	t.Run("a broken store does not lock users out", func(t *testing.T) {
		limit(fs.RateLimitConfig{Store: brokenRateLimitStore{}, IPAttempts: 1})
		assert.Equal(t, 422, login("user02", "wrong"))
		assert.Equal(t, 200, login("user02", "user02"))
	})
}

func TestRateLimitOTP(t *testing.T) {
	config := &testAppConfig{createData: true, mailer: &MockMailer{}}
	local := createLocalAuthProvider(config)
	provider := utils.Must(auth.NewOTPAuthProvider(nil, "")).(*auth.OTPProvider)
	provider.Init(
		func() db.Client { return config.db },
		func() string { return "testApp" },
		func(...string) fs.Mailer { return config.mailer },
		func() *fs.OTPConfig { return &fs.OTPConfig{Enabled: true, Length: 6, Expiration: 300, MaxAttempts: 3} },
	)
	// Requesting new codes must not give an unlimited number of guesses.
	verify := map[fs.SessionType]func(sessionID, otp string) error{
		fs.SessionTypeOTPLogin: func(sessionID, otp string) error {
			_, err := provider.VerifyOTP(newMockContext(), &auth.OTPVerify{SessionID: sessionID, OTP: otp})
			return err
		},
		fs.SessionTypeRecovery: func(sessionID, otp string) error {
			_, err := local.RecoverCheck(newMockContext(), &auth.Confirmation{SessionID: sessionID, OTP: otp})
			return err
		},
	}
	for sessionType, verify := range verify {
		t.Run("verify/"+string(sessionType), func(t *testing.T) {
			limiter, sleep := newRateLimiter(fs.RateLimitConfig{})
			provider.SetRateLimiter(limiter)
			local.SetRateLimiter(limiter)
			try := func(otp string) error {
				id := utils.Must(uuid.NewV7())
				utils.Must(db.Builder[*fs.Session](config.db).Create(context.Background(), entity.New(id).
					Set("user_id", config.user02ID).
					Set("type", string(sessionType)).
					Set("status", string(fs.SessionStatusPendingOTP)).
					Set("otp_hash", utils.Must(auth.HashOTP("123456"))).
					Set("expires_at", time.Now().Add(time.Hour))))
				return verify(id.String(), otp)
			}
			for range 5 {
				assert.ErrorContains(t, try("000000"), auth.MSG_OTP_INVALID)
			}
			assert.ErrorContains(t, try("123456"), auth.MSG_TOO_MANY_ATTEMPTS)
			sleep(time.Second)
			assert.NoError(t, try("123456"))
			assert.NoError(t, try("123456"), "a valid code resets the limit")
		})
	}

	t.Run("request", func(t *testing.T) {
		limiter, _ := newRateLimiter(fs.RateLimitConfig{})
		provider.SetRateLimiter(limiter)
		for _, email := range []string{"user02@site.local", "nobody@site.local"} {
			request := func() error {
				_, err := provider.RequestOTP(newMockContext(), &auth.OTPRequest{Email: email})
				return err
			}
			for range 3 {
				if err := request(); err != nil {
					assert.NotContains(t, err.Error(), auth.MSG_TOO_MANY_ATTEMPTS)
				}
			}
			assert.ErrorContains(t, request(), auth.MSG_TOO_MANY_ATTEMPTS)
		}
	})
}

type userMockContext struct {
	fs.Context
	user *fs.User
}

func (c *userMockContext) User() *fs.User { return c.user }
