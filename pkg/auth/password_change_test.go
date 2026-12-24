package auth_test

import (
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/stretchr/testify/assert"
)

func TestChangePassword(t *testing.T) {
	config := &testAppConfig{activation: "manual", createData: true, mailer: &MockMailer{}}
	provider := createLocalAuthProvider(config)
	provider.SetRateLimiter(auth.NewRateLimiter(func() *fs.RateLimitConfig { return nil }))
	resource := func() *fs.Resource {
		return fs.Post("password/change", provider.ChangePassword, &fs.Meta{Public: true})
	}
	server := createAuthedServer(t, &fs.User{ID: config.user02ID}, resource())
	change := func(current, password, confirmation string) (int, string) {
		return postJSON(t, server, "/password/change",
			`{"current_password":"`+current+`","new_password":"`+password+`","confirm_password":"`+confirmation+`"}`)
	}

	status, _ := postJSON(t, createAuthedServer(t, nil, resource()), "/password/change",
		`{"current_password":"user02","new_password":"next","confirm_password":"next"}`)
	assert.Equal(t, 401, status)

	for _, invalid := range [][3]string{
		{"", "next", "next"}, {"user02", "", ""}, {"user02", "next", "other"}, {"user02", "next", ""},
	} {
		status, _ := change(invalid[0], invalid[1], invalid[2])
		assert.Equal(t, 422, status, invalid)
	}

	status, body := change("wrong", "next", "next")
	assert.Equal(t, 422, status)
	assert.Contains(t, body, auth.MSG_INCORRECT_PASSWORD)

	status, body = change("user02", "next", "next")
	assert.Equal(t, 200, status, body)
	assert.NotContains(t, body, "$2")

	status, _ = change("user02", "again", "again")
	assert.Equal(t, 422, status)
	status, _ = change("next", "again", "again")
	assert.Equal(t, 200, status)

	// Guesses of the current password are limited.
	for range 10 {
		status, _ = change("wrong", "next", "next")
	}
	assert.Equal(t, 429, status)

	utils.Must(db.Builder[*fs.User](config.db).Where(db.EQ("id", config.user02ID)).
		Update(t.Context(), fs.Map{"provider": "github"}))
	provider.SetRateLimiter(auth.NewRateLimiter(func() *fs.RateLimitConfig { return nil }))
	status, body = change("again", "next", "next")
	assert.Equal(t, 400, status)
	assert.Contains(t, body, auth.MSG_NO_LOCAL_ACCOUNT)
}
