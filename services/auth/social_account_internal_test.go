package authservice

import (
	"context"
	"testing"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSocialAccounts(t *testing.T) {
	service, client := newSecurityTestService(t, nil)
	ctx := newSecurityTestContext()
	login := func(user *fs.User) (*fs.User, error) {
		if _, err := service.createLoginResponse(ctx, user); err != nil {
			return nil, err
		}
		return db.Builder[*fs.User](client).
			Where(db.EQ("provider", user.Provider), db.EQ("provider_id", user.ProviderID)).
			First(context.Background())
	}

	// GitHub does not return an email unless it is public.
	for _, id := range []string{"1", "2"} {
		user, err := login(&fs.User{Provider: "github", ProviderID: id, Username: "login" + id})
		require.NoError(t, err)
		assert.Empty(t, user.Email)
		assert.Equal(t, "login"+id, user.Username)
	}

	// The username is taken, but the person must be able to log in.
	user, err := login(&fs.User{Provider: "google", ProviderID: "3", Username: "login1", Email: "third@site.local"})
	require.NoError(t, err)
	assert.Equal(t, "google_3", user.Username)

	_, err = login(&fs.User{Provider: "google", ProviderID: "4", Email: "third@site.local"})
	assert.ErrorContains(t, err, "already have an account")
	_, err = login(&fs.User{Provider: "github", ProviderID: "5", Email: "third@site.local"})
	assert.ErrorContains(t, err, "already have an account")
	_, err = login(&fs.User{Provider: "github", ProviderID: "5", Email: "Third@site.local"})
	assert.ErrorContains(t, err, "already have an account")

	_, err = login(&fs.User{Provider: "github", Email: "no-id@site.local"})
	assert.ErrorContains(t, err, "invalid user")

	_, err = db.Update[*fs.User](context.Background(), client,
		entity.New().Set("active", false), []*db.Predicate{db.EQ("provider_id", "1")})
	require.NoError(t, err)
	_, err = login(&fs.User{Provider: "github", ProviderID: "1"})
	assert.ErrorContains(t, err, "inactive")
}
