package auth_test

import (
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
)

// The rules of a password apply to the password, not to its hash.
func TestPasswordRules(t *testing.T) {
	config := &testAppConfig{activation: "manual", createData: true, mailer: &MockMailer{}}
	provider := createLocalAuthProvider(config)
	minLength, maxLength := 8, 20
	password := utils.Must(config.db.SchemaBuilder().Schema("user")).Field("password")
	password.Validation = &schema.FieldValidation{MinLength: &minLength, MaxLength: &maxLength}
	server := createAuthedServer(t, &fs.User{ID: config.user02ID},
		fs.Post("password/change", provider.ChangePassword, &fs.Meta{Public: true}),
		fs.Post("register", provider.Register, &fs.Meta{Public: true}),
	)
	change := func(next string) (int, string) {
		return postJSON(t, server, "/password/change",
			`{"current_password":"user02","new_password":"`+next+`","confirm_password":"`+next+`"}`)
	}
	register := func(password string) (int, string) {
		return postJSON(t, server, "/register", `{"username":"new","email":"new@site.local","password":"`+
			password+`","password_confirmation":"`+password+`"}`)
	}

	for name, send := range map[string]func(string) (int, string){"change": change, "register": register} {
		status, body := send("s3cr3t")
		assert.Equal(t, 422, status, name)
		assert.Contains(t, body, schema.CodeValidationFailed, name)
		assert.Contains(t, body, "must have at least 8 characters", name)
		assert.NotContains(t, body, "s3cr3t", name)
		status, body = send("long enough")
		assert.Equal(t, 200, status, "%s: %s", name, body)
	}
}
