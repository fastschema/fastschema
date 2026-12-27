// Package apikey creates and reads the keys that programs use instead of a login.
//
// A key looks like fsk_<12 characters>_<43 characters>. The first part identifies it
// in lists and logs, the second one is the secret. Only a hash of the key is stored.
package apikey

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"strings"
)

const (
	// Prefix marks a key, for this server and for tools that search for secrets.
	Prefix = "fsk_"

	idLength     = 12
	secretLength = 43 // 32 bytes in base64
	keyLength    = len(Prefix) + idLength + 1 + secretLength
)

// Some databases do not distinguish upper and lower case, so IDs have no upper case.
var idEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// Key is what the server keeps of a key.
type Key struct {
	ID   string // the public part
	Hash string // of the whole key
}

// New returns a random key. The text is only for the user who creates it.
func New() (text string, key Key) {
	// It never returns an error.
	id, secret := make([]byte, 8), make([]byte, 32)
	_, _ = rand.Read(id)
	_, _ = rand.Read(secret)

	text = Prefix + idEncoding.EncodeToString(id)[:idLength] + "_" + base64.RawURLEncoding.EncodeToString(secret)

	return text, Key{ID: text[len(Prefix) : len(Prefix)+idLength], Hash: hash(text)}
}

// Is reports whether a token is meant to be a key. It may still be malformed.
func Is(token string) bool {
	return strings.HasPrefix(token, Prefix)
}

// Parse reads a key. It returns false if the text cannot be a key, which saves the
// search for it. The result does not refer to the memory of the text.
func Parse(text string) (Key, bool) {
	if len(text) != keyLength || !Is(text) {
		return Key{}, false
	}

	id, secret, _ := strings.Cut(text[len(Prefix):], "_")
	if len(id) != idLength || !containsOnly(id, isIDChar) || !containsOnly(secret, isSecretChar) {
		return Key{}, false
	}

	return Key{ID: strings.Clone(id), Hash: hash(text)}, true
}

// hash needs no salt and no slow function, because a key is random and long.
func hash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func containsOnly(text string, valid func(char byte) bool) bool {
	for i := range len(text) {
		if !valid(text[i]) {
			return false
		}
	}

	return true
}

func isIDChar(char byte) bool {
	return 'a' <= char && char <= 'z' || '2' <= char && char <= '7'
}

func isSecretChar(char byte) bool {
	return 'a' <= char && char <= 'z' || 'A' <= char && char <= 'Z' ||
		'0' <= char && char <= '9' || char == '-' || char == '_'
}
