package jwt_test

import (
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/jwt"
	"github.com/fastschema/fastschema/pkg/utils"
	jwtlib "github.com/golang-jwt/jwt/v4"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Test UUIDs for consistent testing
var (
	testUserID1 = uuid.MustParse("00000000-0000-0000-0000-000000000001")
	testUserID2 = uuid.MustParse("00000000-0000-0000-0000-000000000002")
	testRoleID1 = uuid.MustParse("00000000-0000-0000-0000-000000000001")
	testRoleID2 = uuid.MustParse("00000000-0000-0000-0000-000000000002")
)

func TestGenerateAccessToken(t *testing.T) {
	userClaims := &jwt.UserClaims{
		ID:       testUserID1,
		Username: "testuser",
		Email:    "test@example.com",
		Active:   true,
		RoleIDs:  []uuid.UUID{testRoleID2},
	}
	key := "test-secret-key-32-characters!!"
	expiresAt := time.Now().Add(time.Hour)

	token, exp, err := jwt.GenerateAccessToken(userClaims, key, expiresAt, nil)
	require.NoError(t, err)
	assert.NotEmpty(t, token)
	assert.Equal(t, expiresAt.Unix(), exp.Unix())
}

func TestGenerateAccessTokenDefaultExpiration(t *testing.T) {
	userClaims := &jwt.UserClaims{
		ID:       testUserID1,
		Username: "testuser",
		Email:    "test@example.com",
		Active:   true,
		RoleIDs:  []uuid.UUID{testRoleID2},
	}
	key := "test-secret-key-32-characters!!"

	token, exp, err := jwt.GenerateAccessToken(userClaims, key, time.Time{}, nil)
	require.NoError(t, err)
	assert.NotEmpty(t, token)

	// Should be approximately 7 days from now
	expectedExp := time.Now().Add(time.Hour * 24 * 7)
	assert.WithinDuration(t, expectedExp, exp, time.Minute)
}

func TestGenerateAccessTokenMissingKey(t *testing.T) {
	userClaims := &jwt.UserClaims{
		ID:       testUserID1,
		Username: "testuser",
	}

	_, _, err := jwt.GenerateAccessToken(userClaims, "", time.Now().Add(time.Hour), nil)
	assert.Error(t, err)
}

func TestGenerateAccessTokenWithCustomClaims(t *testing.T) {
	userClaims := &jwt.UserClaims{
		ID:       testUserID1,
		Username: "testuser",
		Email:    "test@example.com",
		Active:   true,
		RoleIDs:  []uuid.UUID{testRoleID2},
	}
	key := "test-secret-key-32-characters!!"
	expiresAt := time.Now().Add(time.Hour)

	customClaimsFunc := func(claims *jwt.AccessTokenClaims) (jwtlib.Claims, error) {
		return claims, nil
	}

	token, _, err := jwt.GenerateAccessToken(userClaims, key, expiresAt, customClaimsFunc)
	require.NoError(t, err)
	assert.NotEmpty(t, token)
}

func TestGenerateRefreshToken(t *testing.T) {
	userID := testUserID1
	sessionID := utils.Must(uuid.NewV7())
	key := "test-secret-key-32-characters!!"
	expiresAt := time.Now().Add(7 * 24 * time.Hour)

	token, err := jwt.GenerateRefreshToken(userID, sessionID, key, expiresAt)
	require.NoError(t, err)
	assert.NotEmpty(t, token)
}

func TestGenerateRefreshTokenMissingKey(t *testing.T) {
	userID := testUserID1
	sessionID := utils.Must(uuid.NewV7())
	expiresAt := time.Now().Add(7 * 24 * time.Hour)

	_, err := jwt.GenerateRefreshToken(userID, sessionID, "", expiresAt)
	assert.Error(t, err)
}

func TestParseAccessToken(t *testing.T) {
	userClaims := &jwt.UserClaims{
		ID:       testUserID1,
		Username: "testuser",
		Email:    "test@example.com",
		Active:   true,
		RoleIDs:  []uuid.UUID{testRoleID2},
	}
	key := "test-secret-key-32-characters!!"
	expiresAt := time.Now().Add(time.Hour)

	token, _, err := jwt.GenerateAccessToken(userClaims, key, expiresAt, nil)
	require.NoError(t, err)

	claims, err := jwt.ParseAccessToken(token, key)
	require.NoError(t, err)
	assert.Equal(t, userClaims.ID, claims.User.ID)
	assert.Equal(t, userClaims.Username, claims.User.Username)
	assert.Equal(t, userClaims.Email, claims.User.Email)
}

func TestParseAccessTokenInvalid(t *testing.T) {
	key := "test-secret-key-32-characters!!"

	_, err := jwt.ParseAccessToken("invalid-token", key)
	assert.Error(t, err)

	_, err = jwt.ParseAccessToken("", key)
	assert.Error(t, err)
}

func TestParseRefreshToken(t *testing.T) {
	userID := testUserID1
	sessionID := utils.Must(uuid.NewV7())
	key := "test-secret-key-32-characters!!"
	expiresAt := time.Now().Add(7 * 24 * time.Hour)

	token, err := jwt.GenerateRefreshToken(userID, sessionID, key, expiresAt)
	require.NoError(t, err)

	claims, err := jwt.ParseRefreshToken(token, key)
	require.NoError(t, err)
	assert.Equal(t, userID, claims.UserID)
	assert.Equal(t, sessionID, claims.SessionID)
}

func TestParseRefreshTokenInvalid(t *testing.T) {
	key := "test-secret-key-32-characters!!"

	_, err := jwt.ParseRefreshToken("invalid-token", key)
	assert.Error(t, err)

	_, err = jwt.ParseRefreshToken("", key)
	assert.Error(t, err)
}

// The clocks of the instances that issue and check a token can be different.
func TestParseTokenClockDifference(t *testing.T) {
	const key = "test-secret-key-32-characters!!"
	in := func(d time.Duration) *jwtlib.NumericDate { return jwtlib.NewNumericDate(time.Now().Add(d)) }

	for name, tt := range map[string]struct {
		claims jwtlib.RegisteredClaims
		key    string
		valid  bool
	}{
		"now":                    {jwtlib.RegisteredClaims{IssuedAt: in(0), ExpiresAt: in(time.Hour)}, key, true},
		"clock ahead":            {jwtlib.RegisteredClaims{IssuedAt: in(20 * time.Second), ExpiresAt: in(time.Hour)}, key, true},
		"clock too far ahead":    {jwtlib.RegisteredClaims{IssuedAt: in(time.Minute), ExpiresAt: in(time.Hour)}, key, false},
		"no time of issue":       {jwtlib.RegisteredClaims{ExpiresAt: in(time.Hour)}, key, true},
		"expired":                {jwtlib.RegisteredClaims{IssuedAt: in(-time.Hour), ExpiresAt: in(-2 * time.Second)}, key, false},
		"expired, clock ahead":   {jwtlib.RegisteredClaims{IssuedAt: in(20 * time.Second), ExpiresAt: in(-2 * time.Second)}, key, false},
		"not valid yet":          {jwtlib.RegisteredClaims{IssuedAt: in(0), NotBefore: in(20 * time.Second), ExpiresAt: in(time.Hour)}, key, false},
		"wrong key, clock ahead": {jwtlib.RegisteredClaims{IssuedAt: in(20 * time.Second), ExpiresAt: in(time.Hour)}, "other", false},
	} {
		sign := func(claims jwtlib.Claims) string {
			return utils.Must(jwtlib.NewWithClaims(jwtlib.SigningMethodHS256, claims).SignedString([]byte(tt.key)))
		}

		_, err := jwt.ParseAccessToken(sign(&jwt.AccessTokenClaims{RegisteredClaims: tt.claims}), key)
		assert.Equal(t, tt.valid, err == nil, "access token: %s: %v", name, err)

		_, err = jwt.ParseRefreshToken(sign(&jwt.RefreshTokenClaims{RegisteredClaims: tt.claims}), key)
		assert.Equal(t, tt.valid, err == nil, "refresh token: %s: %v", name, err)

		_, err = jwtlib.ParseWithClaims(sign(&fs.UserJwtClaims{RegisteredClaims: tt.claims}), &fs.UserJwtClaims{},
			func(*jwtlib.Token) (any, error) { return []byte(key), nil })
		assert.Equal(t, tt.valid, err == nil, "user token: %s: %v", name, err)
	}
}

func TestDefaultConfig(t *testing.T) {
	config := jwt.DefaultConfig()

	assert.Equal(t, 15*time.Minute, config.AccessTokenExpiration)
	assert.Equal(t, 30*24*time.Hour, config.RefreshTokenExpiration)
}

func TestTokenPair(t *testing.T) {
	refreshTokenExpires := time.Now().Add(7 * 24 * time.Hour)
	pair := &jwt.JWTTokens{
		AccessToken:           "access-token",
		AccessTokenExpiresAt:  time.Now().Add(15 * time.Minute),
		RefreshToken:          "refresh-token",
		RefreshTokenExpiresAt: &refreshTokenExpires,
	}

	assert.Equal(t, "access-token", pair.AccessToken)
	assert.WithinDuration(t, time.Now().Add(15*time.Minute), pair.AccessTokenExpiresAt, time.Second)
	assert.Equal(t, "refresh-token", pair.RefreshToken)
	assert.WithinDuration(t, refreshTokenExpires, *pair.RefreshTokenExpiresAt, time.Second)
}

func TestUserToJwtClaims(t *testing.T) {
	user := &fs.User{
		ID:                   testUserID1,
		Username:             "testuser",
		Email:                "test@example.com",
		FirstName:            "Test",
		LastName:             "User",
		Active:               true,
		Provider:             "local",
		ProviderProfileImage: "http://example.com/image.jpg",
		Roles: []*fs.Role{
			{ID: testRoleID1, Name: "admin"},
			{ID: testRoleID2, Name: "user"},
		},
	}

	claims := jwt.UserToJwtClaims(user)

	assert.Equal(t, user.ID, claims.ID)
	assert.Equal(t, user.Username, claims.Username)
	assert.Equal(t, user.Email, claims.Email)
	assert.Equal(t, user.FirstName, claims.FirstName)
	assert.Equal(t, user.LastName, claims.LastName)
	assert.Equal(t, user.Active, claims.Active)
	assert.Equal(t, user.Provider, claims.Provider)
	assert.Equal(t, user.ProviderProfileImage, claims.ProviderProfileImage)
	assert.Equal(t, []uuid.UUID{testRoleID1, testRoleID2}, claims.RoleIDs)
}

func TestJwtClaimsToUser(t *testing.T) {
	claims := &jwt.UserClaims{
		ID:                   testUserID1,
		Username:             "testuser",
		Email:                "test@example.com",
		FirstName:            "Test",
		LastName:             "User",
		Active:               true,
		Provider:             "local",
		ProviderProfileImage: "http://example.com/image.jpg",
		RoleIDs:              []uuid.UUID{testRoleID1, testRoleID2},
	}

	user := jwt.JwtClaimsToUser(claims)

	assert.Equal(t, claims.ID, user.ID)
	assert.Equal(t, claims.Username, user.Username)
	assert.Equal(t, claims.Email, user.Email)
	assert.Equal(t, claims.FirstName, user.FirstName)
	assert.Equal(t, claims.LastName, user.LastName)
	assert.Equal(t, claims.Active, user.Active)
	assert.Equal(t, claims.Provider, user.Provider)
	assert.Equal(t, claims.ProviderProfileImage, user.ProviderProfileImage)
	assert.Equal(t, claims.RoleIDs, user.RoleIDs)

	// Test nil claims
	assert.Nil(t, jwt.JwtClaimsToUser(nil))
}

func TestWrapCustomClaimsFunc(t *testing.T) {
	// Test nil function
	result := jwt.WrapCustomClaimsFunc(nil, nil)
	assert.Nil(t, result)

	// Test function that returns nil
	result = jwt.WrapCustomClaimsFunc(nil, func() fs.JwtCustomClaimsFunc { return nil })
	assert.Nil(t, result)
}
