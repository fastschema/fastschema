package fs_test

import (
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/golang-jwt/jwt/v4"
	"github.com/stretchr/testify/assert"
)

func TestUserJwtClaimsValid(t *testing.T) {
	claims := func(issued, expires time.Duration) fs.UserJwtClaims {
		return fs.UserJwtClaims{RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(time.Now().Add(issued)),
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(expires)),
		}}
	}

	ahead := claims(20*time.Second, time.Hour)
	assert.NoError(t, ahead.Valid())
	assert.NotNil(t, ahead.IssuedAt, "the claims are not changed")

	assert.NoError(t, claims(-time.Minute, time.Hour).Valid())
	assert.ErrorIs(t, claims(time.Minute, time.Hour).Valid(), jwt.ErrTokenUsedBeforeIssued)
	assert.ErrorIs(t, claims(20*time.Second, -2*time.Second).Valid(), jwt.ErrTokenExpired)
	assert.NoError(t, fs.UserJwtClaims{}.Valid())
}
