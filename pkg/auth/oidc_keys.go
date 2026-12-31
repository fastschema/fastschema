package auth

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/fastschema/fastschema/pkg/errors"
)

var errKeysDelay = errors.New("the keys were requested a moment ago")

// oidcKeys are the keys of a provider. The key set of the library loads them again for
// every token that it can not verify, and never forgets a key. Anyone can send tokens,
// so both need a limit.
type oidcKeys struct {
	url    string
	limits oidcLimits
	client *http.Client

	mu          sync.Mutex
	keys        *oidc.RemoteKeySet
	createdAt   time.Time
	requestedAt time.Time
}

func newOIDCKeys(url string, limits oidcLimits) *oidcKeys {
	k := &oidcKeys{url: url, limits: limits, client: newOIDCClient(limits)}
	k.client.Transport = k

	return k
}

// VerifySignature implements oidc.KeySet.
func (k *oidcKeys) VerifySignature(ctx context.Context, token string) ([]byte, error) {
	payload, err := k.current().VerifySignature(ctx, token)
	if errors.Is(err, errKeysDelay) {
		// The keys can arrive after the library has looked for them, for example when
		// several users log in at the same time after a start.
		payload, err = k.current().VerifySignature(ctx, token)
	}
	if errors.Is(err, errKeysDelay) {
		// Every made-up token leads here, so the log only gets the reason.
		return nil, errKeysDelay
	}

	return payload, err
}

func (k *oidcKeys) current() *oidc.RemoteKeySet {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := time.Now()
	// A new set needs a request, so it has to wait until one is allowed.
	if k.keys == nil || now.Sub(k.createdAt) > k.limits.keysLifetime && now.Sub(k.requestedAt) >= k.limits.keysDelay {
		k.keys = oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), k.client), k.url)
		k.createdAt = now
	}

	return k.keys
}

// RoundTrip implements http.RoundTripper for the requests of the key set.
func (k *oidcKeys) RoundTrip(r *http.Request) (*http.Response, error) {
	k.mu.Lock()
	now := time.Now()
	wait := now.Sub(k.requestedAt) < k.limits.keysDelay
	if !wait {
		k.requestedAt = now
	}
	k.mu.Unlock()
	if wait {
		return nil, errKeysDelay
	}

	return limitedTransport{}.RoundTrip(r)
}
