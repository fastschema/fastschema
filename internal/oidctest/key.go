package oidctest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/go-jose/go-jose/v4"
)

// Key signs tokens and is published under its ID.
type Key struct {
	ID        string
	Algorithm jose.SignatureAlgorithm
	private   crypto.Signer
}

// RSAKey returns a new key for RS256.
func RSAKey(id string) *Key {
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}

	return &Key{ID: id, Algorithm: jose.RS256, private: private}
}

// ECKey returns a new key for ES256.
func ECKey(id string) *Key {
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}

	return &Key{ID: id, Algorithm: jose.ES256, private: private}
}

// Public returns the key as providers publish it.
func (k *Key) Public() jose.JSONWebKey {
	return jose.JSONWebKey{Key: k.private.Public(), KeyID: k.ID, Algorithm: string(k.Algorithm), Use: "sig"}
}

// Sign returns a token with the claims.
func (k *Key) Sign(claims map[string]any) string {
	return sign(k.Algorithm, k.private, k.ID, claims)
}

// SignHMAC signs with the public key as the secret. A server that takes the algorithm
// from the token would accept it.
func (k *Key) SignHMAC(claims map[string]any) string {
	public, err := x509.MarshalPKIXPublicKey(k.private.Public())
	if err != nil {
		panic(err)
	}

	return sign(jose.HS256, public, k.ID, claims)
}

// Unsigned returns a token with the algorithm "none".
func Unsigned(claims map[string]any) string {
	return encode(map[string]any{"alg": "none", "typ": "JWT"}) + "." + encode(claims) + "."
}

// AccessTokenHash returns the at_hash of an access token for a key with SHA-256.
func AccessTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:len(sum)/2])
}

func sign(algorithm jose.SignatureAlgorithm, key any, id string, claims map[string]any) string {
	options := (&jose.SignerOptions{}).WithType("JWT")
	if id != "" {
		options = options.WithHeader("kid", id)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: algorithm, Key: key}, options)
	if err != nil {
		panic(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		panic(err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		panic(err)
	}
	token, err := signed.CompactSerialize()
	if err != nil {
		panic(err)
	}

	return token
}

func encode(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}

	return base64.RawURLEncoding.EncodeToString(data)
}

// ReplaceClaims returns the token with other claims and the old signature.
func ReplaceClaims(token string, claims map[string]any) string {
	parts := strings.Split(token, ".")
	return parts[0] + "." + encode(claims) + "." + parts[2]
}
