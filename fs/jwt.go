package fs

import (
	"time"

	jwt "github.com/golang-jwt/jwt/v4"
	"github.com/google/uuid"
)

// UserJwtClaims represents the claims in a user JWT
type UserJwtClaims struct {
	jwt.RegisteredClaims

	User *User `json:"user"`
	// SessionID is the session of the login. The token is revoked with it. Custom
	// claims have to keep it, for example by embedding these claims.
	SessionID *uuid.UUID `json:"sid,omitempty"`
}

// maxClockDifference is how far the clock of the instance that issued a token can be
// ahead of the clock of the one that checks it.
const maxClockDifference = 30 * time.Second

// ValidateJwtClaims checks the times of a token. It accepts one that seems to be from
// the near future: the clocks of two instances are never the same, and a clock can be
// set back. The time of expiry is exact.
func ValidateJwtClaims(claims jwt.RegisteredClaims) error {
	if claims.IssuedAt != nil && time.Until(claims.IssuedAt.Time) <= maxClockDifference {
		claims.IssuedAt = nil
	}

	return claims.Valid()
}

// Valid implements jwt.Claims.
func (c UserJwtClaims) Valid() error {
	return ValidateJwtClaims(c.RegisteredClaims)
}

// JwtCustomClaimsFunc is a function that allows customization of JWT claims
type JwtCustomClaimsFunc func(Context, *UserJwtClaims) (jwt.Claims, error)

// JWTTokens represents both access and refresh tokens
type JWTTokens struct {
	AccessToken           string     `json:"token"`
	AccessTokenExpiresAt  time.Time  `json:"expires"`
	RefreshToken          string     `json:"refresh_token,omitempty"`
	RefreshTokenExpiresAt *time.Time `json:"refresh_token_expires,omitempty"`
}
