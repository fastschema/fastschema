package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGoogleIDTokenVerifier(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	requests, status := 0, http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Cache-Control", "public, max-age=100, must-revalidate")
		w.Header().Set("Age", "40")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
			{"kid": "elliptic", "kty": "EC"},
			{
				"kid": "1", "kty": "RSA",
				"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
			},
		}})
	}))
	defer server.Close()

	now := time.Now()
	newVerifier := func() *googleIDTokenVerifier {
		return &googleIDTokenVerifier{certsURL: server.URL, now: func() time.Time { return now }}
	}
	claims := func(changes jwt.MapClaims) jwt.MapClaims {
		all := jwt.MapClaims{"sub": "42", "aud": "client", "email": "a@site.local", "exp": now.Add(time.Hour).Unix()}
		for name, value := range changes {
			if all[name] = value; value == nil {
				delete(all, name)
			}
		}
		return all
	}
	sign := func(method jwt.SigningMethod, signKey any, keyID string, content jwt.MapClaims) string {
		token := jwt.NewWithClaims(method, content)
		token.Header["kid"] = keyID
		signed, err := token.SignedString(signKey)
		require.NoError(t, err)
		return signed
	}

	valid := sign(jwt.SigningMethodRS256, key, "1", claims(nil))
	token, err := newVerifier().verify(context.Background(), valid, "client")
	require.NoError(t, err)
	assert.Equal(t, "42", token.Subject)
	assert.Equal(t, "a@site.local", token.Claims["email"])

	// The clock of the server can be behind the clock of Google.
	early := sign(jwt.SigningMethodRS256, key, "1", claims(jwt.MapClaims{"iat": now.Add(time.Minute).Unix()}))
	_, err = newVerifier().verify(context.Background(), early, "client")
	assert.NoError(t, err)

	for name, idToken := range map[string]string{
		"not a token":       "invalid",
		"other key":         sign(jwt.SigningMethodRS256, otherKey, "1", claims(nil)),
		"unknown key":       sign(jwt.SigningMethodRS256, key, "2", claims(nil)),
		"key of other type": sign(jwt.SigningMethodRS256, key, "elliptic", claims(nil)),
		"expired":           sign(jwt.SigningMethodRS256, key, "1", claims(jwt.MapClaims{"exp": now.Add(-time.Second).Unix()})),
		"no expiry":         sign(jwt.SigningMethodRS256, key, "1", claims(jwt.MapClaims{"exp": nil})),
		"other audience":    sign(jwt.SigningMethodRS256, key, "1", claims(jwt.MapClaims{"aud": "other"})),
		"no audience":       sign(jwt.SigningMethodRS256, key, "1", claims(jwt.MapClaims{"aud": nil})),
		"no subject":        sign(jwt.SigningMethodRS256, key, "1", claims(jwt.MapClaims{"sub": nil})),
		"no signature":      sign(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, "1", claims(nil)),
		"public key as secret": sign(
			jwt.SigningMethodHS256, key.N.Bytes(), "1", claims(nil),
		),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := newVerifier().verify(context.Background(), idToken, "client")
			assert.Error(t, err)
		})
	}

	// The keys are reused for 100-40 seconds.
	verifier := newVerifier()
	requests = 0
	for _, step := range []struct {
		after    time.Duration
		requests int
	}{{0, 1}, {59 * time.Second, 1}, {2 * time.Second, 2}} {
		now = now.Add(step.after)
		_, err := verifier.verify(context.Background(), valid, "client")
		assert.NoError(t, err)
		assert.Equal(t, step.requests, requests)
	}

	// Tokens for another app do not cause requests.
	requests = 0
	_, err = newVerifier().verify(context.Background(), valid, "other")
	assert.ErrorContains(t, err, "another audience")
	assert.Zero(t, requests)

	status = http.StatusInternalServerError
	_, err = newVerifier().verify(context.Background(), valid, "client")
	assert.ErrorContains(t, err, "unexpected status 500")
}
