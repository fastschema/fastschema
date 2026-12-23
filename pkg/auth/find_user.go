package auth

import (
	"context"
	"strings"
	"sync"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/utils"
)

// emailSpellings returns the email as it was written and in lower case. An account
// keeps the spelling of its registration, but people do not write their address in
// the same way every time.
func emailSpellings(email string) []any {
	email = strings.TrimSpace(email)
	if lower := strings.ToLower(email); lower != email {
		return []any{email, lower}
	}

	return []any{email}
}

// findUserByEmail returns nil if there is no user with the email.
func findUserByEmail(
	c context.Context,
	client db.Client,
	email string,
	fields []string,
	predicates ...*db.Predicate,
) (*fs.User, error) {
	users, err := db.Builder[*fs.User](client).
		Where(db.In("email", emailSpellings(email))).
		Where(predicates...).
		Select(fields...).
		Get(c)
	if err != nil {
		return nil, err
	}

	return preferUser(users, func(user *fs.User) bool { return user.Email == strings.TrimSpace(email) }), nil
}

// findUserByLogin returns the user with the email or username, or nil. A username
// can look like the email of someone else, who must still be able to log in.
func findUserByLogin(c context.Context, client db.Client, login string, fields []string) (*fs.User, error) {
	users, err := db.Builder[*fs.User](client).
		Where(db.Or(
			db.EQ("username", login),
			db.In("email", emailSpellings(login)),
		)).
		Select(fields...).
		Get(c)
	if err != nil {
		return nil, err
	}

	return preferUser(
		users,
		func(user *fs.User) bool { return user.Email == login },
		func(user *fs.User) bool { return strings.EqualFold(user.Email, login) },
	), nil
}

// preferUser returns the user that matches the first condition possible.
func preferUser(users []*fs.User, conditions ...func(user *fs.User) bool) *fs.User {
	for _, condition := range conditions {
		for _, user := range users {
			if condition(user) {
				return user
			}
		}
	}
	if len(users) > 0 {
		return users[0]
	}

	return nil
}

var unknownPasswordHash = sync.OnceValue(func() string {
	hash, _ := utils.GenerateHash(utils.RandomString(16))
	return hash
})

// checkPassword reports whether the password is right. It takes the same time if
// there is no user or if the user has no password, so that the time of a login does
// not tell which accounts exist.
func checkPassword(user *fs.User, password string) bool {
	if user == nil || user.Password == "" {
		_ = utils.CheckHash(password, unknownPasswordHash())
		return false
	}

	return utils.CheckHash(password, user.Password) == nil
}
