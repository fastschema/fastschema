package authservice

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastschema/fastschema/db"
	"github.com/fastschema/fastschema/entity"
	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/errors"
	"github.com/golang-jwt/jwt/v4"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func tokenIsValid(t *testing.T, service *AuthService, token string) bool {
	t.Helper()
	claims := &fs.UserJwtClaims{}
	_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return []byte(securityTestKey), nil })
	require.NoError(t, err)
	check, err := service.checkToken(context.Background(), claims)
	require.NoError(t, err)
	return check.state == tokenValid
}

func TestRefreshTokenCanBeUsedOnce(t *testing.T) {
	service, client := newSecurityTestService(t, &fs.AuthConfig{EnableRefreshToken: true})
	user := newSecurityTestUser(t, service, "user")
	for range 5 {
		tokens, err := service.GenerateJWTTokens(newSecurityTestContext(), user)
		require.NoError(t, err)

		var wg sync.WaitGroup
		var succeeded atomic.Int32
		start := make(chan struct{})
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for {
					_, err := service.RefreshToken(newSecurityTestContext(), &RefreshTokenRequest{tokens.RefreshToken})
					if err == nil {
						succeeded.Add(1)
					}
					// SQLite refuses some of the parallel requests. Clients try again.
					if err == nil || errors.Is(err, errors.Unauthorized()) {
						return
					}
				}
			}()
		}
		close(start)
		wg.Wait()
		assert.Equal(t, int32(1), succeeded.Load())

		// Requests that were sent at the same time are no reason to log out.
		count, err := db.Builder[*fs.Session](client).Where(db.EQ("user_id", user.ID)).Count(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 1, count)
		_, err = db.Delete[*fs.Session](context.Background(), client, []*db.Predicate{db.EQ("user_id", user.ID)})
		require.NoError(t, err)
	}
}

func TestReusedRefreshTokenEndsTheSession(t *testing.T) {
	service, client := newSecurityTestService(t, &fs.AuthConfig{EnableRefreshToken: true})
	user := newSecurityTestUser(t, service, "user")
	ctx := newSecurityTestContext()
	refresh := func(token string) (*fs.JWTTokens, error) {
		return service.RefreshToken(ctx, &RefreshTokenRequest{token})
	}

	otherDevice, err := service.GenerateJWTTokens(ctx, user)
	require.NoError(t, err)
	first, err := service.GenerateJWTTokens(ctx, user)
	require.NoError(t, err)
	second, err := refresh(first.RefreshToken)
	require.NoError(t, err)
	third, err := refresh(second.RefreshToken)
	require.NoError(t, err)

	// The answer of a refresh can get lost, so a repeated request is not an attack.
	_, err = refresh(second.RefreshToken)
	require.Error(t, err)
	assert.True(t, tokenIsValid(t, service, third.AccessToken))

	_, err = client.Exec(context.Background(), "UPDATE sessions SET last_activity_at = ?", time.Now().Add(-time.Minute))
	require.NoError(t, err)
	_, err = refresh(first.RefreshToken)
	require.Error(t, err)
	assert.False(t, tokenIsValid(t, service, third.AccessToken))
	_, err = refresh(third.RefreshToken)
	assert.Error(t, err)
	assert.True(t, tokenIsValid(t, service, otherDevice.AccessToken))
	_, err = refresh(otherDevice.RefreshToken)
	assert.NoError(t, err)
}

func TestPasswordChangeEndsSessions(t *testing.T) {
	changes := map[string]*entity.Entity{
		"field": entity.New().Set("password", "new password"),
		"set":   entity.New().Set("$set", entity.New().Set("password", "new password")),
	}
	for name, change := range changes {
		for _, inTx := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, transaction %t", name, inTx), func(t *testing.T) {
				service, client := newSecurityTestService(t, &fs.AuthConfig{EnableRefreshToken: true})
				user, other := newSecurityTestUser(t, service, "user"), newSecurityTestUser(t, service, "other")
				ctx := newSecurityTestContext()
				tokens, err := service.GenerateJWTTokens(ctx, user)
				require.NoError(t, err)
				otherTokens, err := service.GenerateJWTTokens(ctx, other)
				require.NoError(t, err)
				update := func(data *entity.Entity) {
					run := func(client db.Client) error {
						_, err := db.Update[*fs.User](ctx, client, data, []*db.Predicate{db.EQ("id", user.ID)})
						return err
					}
					if inTx {
						require.NoError(t, db.WithTx(client, ctx, run))
					} else {
						require.NoError(t, run(client))
					}
				}

				update(entity.New().Set("first_name", "New name"))
				update(entity.New().Set("password", ""))
				assert.True(t, tokenIsValid(t, service, tokens.AccessToken))

				update(change)
				assert.False(t, tokenIsValid(t, service, tokens.AccessToken))
				_, err = service.RefreshToken(ctx, &RefreshTokenRequest{tokens.RefreshToken})
				assert.Error(t, err)
				assert.True(t, tokenIsValid(t, service, otherTokens.AccessToken))

				tokens, err = service.GenerateJWTTokens(ctx, user)
				require.NoError(t, err)
				assert.True(t, tokenIsValid(t, service, tokens.AccessToken))
			})
		}
	}
}

func TestLoginRemovesUsedEmailTokens(t *testing.T) {
	service, client := newSecurityTestService(t, nil)
	user := newSecurityTestUser(t, service, "user")
	for _, expiresAt := range []time.Time{time.Now().Add(-time.Hour), time.Now().Add(time.Hour)} {
		_, err := db.Create[*fs.Session](context.Background(), client, entity.New(uuid.New()).
			Set("user_id", uuid.Nil).Set("status", "inactive").Set("expires_at", expiresAt))
		require.NoError(t, err)
	}
	_, err := service.GenerateJWTTokens(newSecurityTestContext(), user)
	require.NoError(t, err)
	count, err := db.Builder[*fs.Session](client).Where(db.EQ("user_id", uuid.Nil)).Count(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

func TestOTCStoreForgetsUnusedCodes(t *testing.T) {
	store := newOTCStore()
	now := time.Now()
	for range 10 {
		store.mint(&fs.JWTTokens{}, "", now)
	}
	code := store.mint(&fs.JWTTokens{}, "", now.Add(2*otcTTL))
	count := 0
	store.m.Range(func(any, any) bool { count++; return true })
	assert.Equal(t, 1, count)
	_, ok := store.take(code, now.Add(2*otcTTL))
	assert.True(t, ok)
}
