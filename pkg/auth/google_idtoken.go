package auth

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v4"
)

// googleCertsURL has the public keys that Google signs ID tokens with.
const googleCertsURL = "https://www.googleapis.com/oauth2/v3/certs"

// GoogleIDToken is the verified content of an ID token.
type GoogleIDToken struct {
	Subject string
	Claims  map[string]any
}

// googleIDTokenVerifier checks ID tokens of Google. The library of Google can do the
// same, but adds gRPC and OpenTelemetry to the binary, about 3 MB.
type googleIDTokenVerifier struct {
	certsURL string
	now      func() time.Time

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	expires time.Time
}

var defaultGoogleIDTokenVerifier = &googleIDTokenVerifier{certsURL: googleCertsURL, now: time.Now}

// verify checks the signature, the audience and the expiry of a token.
func (v *googleIDTokenVerifier) verify(ctx context.Context, idToken, audience string) (*GoogleIDToken, error) {
	claims := jwt.MapClaims{}
	// The parser would also reject tokens that were issued in the future, which
	// happens if the clock of the server is a bit slow.
	parser := jwt.NewParser(jwt.WithValidMethods([]string{"RS256"}), jwt.WithoutClaimsValidation())
	if _, err := parser.ParseWithClaims(idToken, claims, func(token *jwt.Token) (any, error) {
		// This is checked first, so that wrong tokens do not cause requests to Google.
		if err := v.checkClaims(claims, audience); err != nil {
			return nil, err
		}
		keyID, _ := token.Header["kid"].(string)

		return v.key(ctx, keyID)
	}); err != nil {
		return nil, err
	}

	subject, _ := claims["sub"].(string)

	return &GoogleIDToken{Subject: subject, Claims: claims}, nil
}

func (v *googleIDTokenVerifier) checkClaims(claims jwt.MapClaims, audience string) error {
	if tokenAudience, _ := claims["aud"].(string); audience == "" || tokenAudience != audience {
		return errors.New("the token is for another audience")
	}
	if !claims.VerifyExpiresAt(v.now().Unix(), true) {
		return errors.New("the token is expired")
	}
	if subject, _ := claims["sub"].(string); subject == "" {
		return errors.New("the token has no subject")
	}

	return nil
}

// key returns a public key of Google. They are kept as long as Google allows it.
func (v *googleIDTokenVerifier) key(ctx context.Context, id string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	keys, valid := v.keys, v.now().Before(v.expires)
	v.mu.Unlock()

	if !valid {
		// Other requests must not wait for this one if Google is slow.
		var (
			maxAge time.Duration
			err    error
		)
		if keys, maxAge, err = v.fetchKeys(ctx); err != nil {
			return nil, fmt.Errorf("load the keys of Google: %w", err)
		}
		v.mu.Lock()
		v.keys, v.expires = keys, v.now().Add(maxAge)
		v.mu.Unlock()
	}

	if key, ok := keys[id]; ok {
		return key, nil
	}

	return nil, fmt.Errorf("unknown key %q", id)
}

func (v *googleIDTokenVerifier) fetchKeys(ctx context.Context) (map[string]*rsa.PublicKey, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.certsURL, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := httpClient().Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}

	var set struct {
		Keys []struct {
			ID       string `json:"kid"`
			Type     string `json:"kty"`
			Modulus  string `json:"n"`
			Exponent string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&set); err != nil {
		return nil, 0, err
	}

	keys := map[string]*rsa.PublicKey{}
	for _, key := range set.Keys {
		if key.Type != "RSA" {
			continue
		}
		n, err := base64.RawURLEncoding.DecodeString(key.Modulus)
		if err != nil {
			return nil, 0, err
		}
		e, err := base64.RawURLEncoding.DecodeString(key.Exponent)
		if err != nil {
			return nil, 0, err
		}
		keys[key.ID] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}

	return keys, cacheDuration(resp.Header), nil
}

// cacheDuration returns how long a response can be reused, 0 if it does not say so.
func cacheDuration(header http.Header) time.Duration {
	maxAge := 0
	for directive := range strings.SplitSeq(header.Get("Cache-Control"), ",") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(directive), "max-age="); ok {
			maxAge, _ = strconv.Atoi(value)
		}
	}
	age, _ := strconv.Atoi(header.Get("Age"))

	return time.Duration(max(maxAge-age, 0)) * time.Second
}
