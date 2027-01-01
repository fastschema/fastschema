package auth

import (
	"net/http"
	"testing"

	"github.com/fastschema/fastschema/internal/oidctest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripper func(r *http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A login can look for the keys just before the request of another login has loaded them.
func TestOIDCKeysArriveDuringLogin(t *testing.T) {
	t.Parallel()
	idp := oidctest.New(t)
	key := oidctest.RSAKey("current")
	idp.Keys(key)
	keys := newOIDCKeys(idp.URL+"/keys", defaultOIDCLimits)
	requests := 0
	keys.client.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
		if requests++; requests == 1 {
			// The library can give this answer to the next check too, which only
			// happens without keys. A new set does not have the answer.
			keys.mu.Lock()
			keys.keys = nil
			keys.mu.Unlock()

			return nil, errKeysDelay
		}

		return keys.RoundTrip(r)
	})

	payload, err := keys.VerifySignature(t.Context(), key.Sign(idp.TokenClaims(nil)))
	require.NoError(t, err)
	assert.Contains(t, string(payload), idp.URL)
	assert.Equal(t, 1, idp.Requests("/keys"))
}
